import curses
import subprocess
import sys
import threading
import time
import traceback
import psycopg2


from contextlib import contextmanager
from functools import wraps
from .config import Config

_global_connection = None
_global_connection_lock = threading.Lock()
_last_connect_time = None

# 记录上次刷新动态内存的时间
_last_refresh_times = {}
# 记录上次的CPU使用率
_last_cpu_usage = 0

# 记录GstopRefresher上次刷新完成的时间
_last_refresh_time = 0

def get_connection():
    global _global_connection
    global _global_connection_lock
    global _last_connect_time

    with _global_connection_lock:
        if _global_connection is not None:
            return _global_connection

        current_time = time.time()
        if _last_connect_time is not None and (current_time - _last_connect_time) <= 1:
            return None

        _last_connect_time = current_time

        if not Config.get("main.password_free"):
            conn = psycopg2.connect(dbname=Config.get("main.database"),
                                          port=Config.get("main.port"),
                                          user=Config.get("main.user"),
                                          password=Config.get("main.db_password"))
        else:
            conn = psycopg2.connect(dbname=Config.get("main.database"),
                                          port=Config.get("main.port"),
                                          user=Config.get("main.user"))

        if conn is not None:
            conn.set_session(readonly=False, autocommit=True)
            _global_connection = conn
        return _global_connection

def check_connection():
    global _global_connection
    global _global_connection_lock

    try:
        cursor = _global_connection.cursor()
        cursor.execute("SELECT 1")
        cursor.close()
        return

    except Exception as e:
        with _global_connection_lock:
            _global_connection.close()
            _global_connection = None
        return

def create_connection(database):
    if not Config.get("main.password_free"):
        return None

    conn = psycopg2.connect(dbname=database, port=Config.get("main.port"), user=Config.get("main.user"))
    if conn is not None:
        conn.set_session(readonly=False, autocommit=True)

    return conn

def execute_query_on_user_db(logger, query):
    conn = get_connection()
    if conn is None:
        logger.warning("Connection is None when exec query: %s", query)
        return None

    query_db = """SELECT datname FROM pg_database WHERE datdba <> 10;"""
    try:
        cursor = conn.cursor()
        cursor.execute(query_db)
        user_db = cursor.fetchall()
        cursor.close()
    except Exception as e:
        logger.error(f"Exec query '{query_db}' failed: {e}")
        check_connection()
        return None

    query_result_dict = dict()
    for row in user_db:
        db_name = row[0]
        user_db_conn = create_connection(db_name)
        if user_db_conn is None:
            logger.warning(f"Create connection to database {db_name} failed")
            continue

        cursor = None
        try:
            cursor = user_db_conn.cursor()
            cursor.execute(query)
            result = cursor.fetchall()
            query_result_dict[db_name] = result
        except Exception as e:
            logger.error(f"Exec query '{query}' in database '{db_name}' failed: {e}")
        finally:
            if cursor:
                cursor.close()
            user_db_conn.close()
        continue

    return query_result_dict

def update_cpu_usage(cpu_usage):
    global _last_cpu_usage
    _last_cpu_usage = cpu_usage

def should_refresh_memory(key):
    """
    检查是否需要刷新动态内存

    Returns:
        bool: True表示需要刷新，False表示不需要
    """
    # check cpu
    global _last_cpu_usage
    if _last_cpu_usage >= Config.get("main.dynamic_mem_cpu_thresh"):
        return False

    # check interval
    global _last_refresh_times
    current_time = time.time()

    last_refresh_time = _last_refresh_times.get(key)
    if last_refresh_time is None or current_time - last_refresh_time >= Config.get("main.dynamic_mem_interval"):
        _last_refresh_times[key] = current_time
        return True

    return False

def update_refresh_time():
    global _last_refresh_time
    _last_refresh_time = time.time()

def should_exit():
    """
    检查是否需要退出进程

    Returns:
        bool: True表示需要退出，False表示不需要退出
    """
    global _last_refresh_time
    current_time = time.time()

    # check interval
    if _last_refresh_time != 0 and current_time - _last_refresh_time >= 300: # 5m
        return True

    return False

def get_input_number(stdscr):
    input_str = ""
    while True:
        char_code = stdscr.getch()
        if char_code in [10, 13]: # 回车键确认输入 (ASCII 10或13)
            break
        elif char_code in [127, 8]: # 退格键处理 (ASCII 127或8)
            if input_str:
                input_str = input_str[:-1]
                stdscr.addstr('\b \b')
        elif 48 <= char_code <= 57: # 数字输入
            char_input = chr(char_code)
            input_str += char_input
            stdscr.addstr(char_input)
        stdscr.refresh()
    try:
        return int(input_str) if input_str else 0
    except ValueError:
        return 0

def terminate_confirm_passed(stdscr):
    def safe_chr(value):
        if value < 0:
            return "•"

        if 0 <= value <= 0x10FFFF:
            try:
                return chr(value)
            except (ValueError, TypeError):
                return "?"
        else:
            return "?"

    cursor_y, cursor_x = stdscr.getyx()

    confirm_str = "Confirm again whether you need to execute the terminate command (y/n): "
    stdscr.addstr(confirm_str, curses.color_pair(5) | curses.A_BOLD)

    result = False
    while True:
        input_char = stdscr.getch()
        curses.flushinp()

        # 回车键确认输入 (ASCII 10或13)
        if input_char in [10, 13]:
            stdscr.move(cursor_y + 1, 0)
            return result
        elif input_char == ord('y'):
            result = True
        else:
            result = False

        char_display = safe_chr(input_char)
        stdscr.addstr(cursor_y, len(confirm_str), char_display, curses.color_pair(5) | curses.A_BOLD)
        stdscr.refresh()

@contextmanager
def time_statistics_context(logger, name):
    start_time = time.time()
    yield
    end_time = time.time()
    elapsed_time = end_time - start_time
    if elapsed_time > Config.get("main.refresh_analyze_time_thresh"):
        logger.warning(f"Module: '{name}' executed finished in {elapsed_time:.4f} seconds")

def refresh_analyze_wrapper(logger, name, func):
    """
    监控模块Refresh以及应急预案模块Analyze的wrapper函数
    """
    with time_statistics_context(logger, name):
        try:
            func()
        except Exception:
            logger.error("Exception Traceback:\n%s", traceback.format_exc())

def log_slow_function(logger):
    """
    执行SQL语句以及操作系统命令的wrapper函数
    """
    def decorator(func):
        @wraps(func)
        def wrapper(*args, **kwargs):
            start_time = time.time()
            result = func(*args, **kwargs)
            elapsed_time = time.time() - start_time
            if elapsed_time > Config.get("main.sql_command_time_thresh"):
                logger.warning(f"Slow func: {func.__name__}  Time used: {elapsed_time:.3f}s  Args: args={args}, kwargs={kwargs}")
            return result
        return wrapper
    return decorator

def create_execute_query(logger):
    @log_slow_function(logger)
    def execute_query(query):
        """
        执行SQL语句，返回查询结果

        :param query: 要执行的SQL语句
        :return: 查询结果 (以列表的形式返回每一行)
        """
        connection = get_connection()
        if connection is None:
            logger.warning("Connection is None when exec query: %s", query)
            return None

        try:
            cursor = connection.cursor()
            cursor.execute(query)
            result = cursor.fetchall()
            cursor.close()
            return result

        except Exception as e:
            logger.error(f"Exec query '{query}' failed: {e}")
            check_connection()
            return None

    return execute_query

def get_execute_query(logger):
    return create_execute_query(logger)

def create_execute_noreturn_query(logger):
    @log_slow_function(logger)
    def execute_noreturn_query(query):
        """
        执行SQL语句，返回True或者False表示SQL的执行结果

        :param query: 要执行的SQL语句
        :return: 执行结果
        """
        connection = get_connection()
        if connection is None:
            logger.warning("Connection is None when exec query: %s", query)
            return None

        try:
            cursor = connection.cursor()
            cursor.execute(query)
            cursor.close()
            return True

        except Exception as e:
            logger.error(f"Exec query '{query}' failed: {e}")
            check_connection()
            return False

    return execute_noreturn_query

def get_execute_noreturn_query(logger):
    return create_execute_noreturn_query(logger)

def create_execute_os_command(logger):
    @log_slow_function(logger)
    def execute_os_command(command, checking=True):
        kwargs = {
            'shell': True,
            'check': checking,
            'stdout': subprocess.PIPE,
            'stderr': subprocess.PIPE
        }
        if sys.version_info >= (3, 7):
            kwargs['text'] = True
        else:
            kwargs['universal_newlines'] = True
        try:
            process = subprocess.run(command, **kwargs)
            if process.stderr:
                logger.error(f"Exec command '{command}' meets error: {process.stderr}")
                return None
            return process.stdout.strip()
        except Exception as e:
            logger.error(f"Exec command '{command}' failed: {e}")
            return None

    return execute_os_command

def get_execute_os_command(logger):
    return create_execute_os_command(logger)

def build_workload_rule_cmd(unique_sql_id):
    """
    select gs_add_workload_rule(
    'sqlid',            -- 限流类型，这里采用 “根据Unique SQL ID进行限流”
    'Rule_1',           -- 限流规则名称（仅显示用）
    '',                 -- 限流规则生效的数据库名称数组，区分大小写，为空表示所有数据库生效，示例：{db1, db2}
    '',                 -- 限流规则生效的开始时间，为空表示从当前时间开始生效
    '',                 -- 限流规则生效的结束时间，为空表示一直生效
    '0',               -- 限流规则设置的最大并发数，为0表示完全禁止
    '{id=343801306}'    -- 限流规则的具体参数，这里id指Unique SQL ID
    );
    """
    rule_name = f"Rule_{unique_sql_id}"
    rule_parameter = f"{{id={unique_sql_id}}}"
    command = f"SELECT gs_add_workload_rule('sqlid', '{rule_name}', '', '', '', '10', '{rule_parameter}');"
    return command

def build_abort_patch_cmd(unique_sql_id):
    patch_name = f"Patch_{unique_sql_id}"
    command = f"SELECT * FROM dbe_sql_util.create_abort_sql_patch('{patch_name}', {unique_sql_id});"
    return command

def run_command_background(logger, cmd, timeout=10):
    """
    在后台线程中执行命令，不阻塞主线程

    Args:
        logger: 记录日志
        cmd: 命令列表
        timeout: 超时时间（秒）
    """

    def target():
        logger.warning(f"Exec background command: {' '.join(cmd)}")
        proc = subprocess.Popen(
            cmd,
            shell=True,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL
        )
        try:
            proc.wait(timeout=timeout)
            logger.warning(f"Exec background command finished, ret: {proc.returncode}")

        except subprocess.TimeoutExpired:
            logger.warning(f"Exec background command timeout")
            proc.terminate()
            try:
                proc.wait(timeout=5)
            except subprocess.TimeoutExpired:
                proc.kill()
                proc.wait()
            logger.warning(f"Terminate background command finished")

    thread = threading.Thread(target=target, daemon=True)
    thread.start()
    return thread

def run_query_background(logger, query):
    """
    在后台线程中执行查询语句，不阻塞主线程

    Args:
        logger: 记录日志
        query: 查询列表
    """

    def target():
        logger.warning(f"Exec background query: {query}")

        connection = get_connection()
        if connection is None:
            logger.warning("Connection is None when exec query: %s", query)
            return None

        try:
            cursor = connection.cursor()
            cursor.execute(query)
            cursor.close()
            logger.warning(f"Exec background query finished")
            return True

        except Exception as e:
            logger.error(f"Exec background query '{query}' failed: {e}")
            check_connection()
            return False

    thread = threading.Thread(target=target, daemon=True)
    thread.start()
    return thread