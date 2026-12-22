from .monitor_base import Monitor
from common.config import Config
from common import alarm, constants, util
import curses

MONITOR_NAME = 'session'
MONITOR_HEIGHT = 31
MONITOR_LOG_LEVEL = 'WARNING'
MONITOR_CONFIG = "./monitor/session.cfg"

LOCK_HOLDER = "H"
LOCK_WAITER = "W"
LOCK_HOLDER_WAITER = "H&W"

BLK_PRIORITY_MAP = {
    LOCK_HOLDER: 1,
    LOCK_HOLDER_WAITER: 2,
    LOCK_WAITER: 3
}

class SessionMonitor(Monitor):
    def __init__(self):
        super().__init__(MONITOR_NAME, MONITOR_HEIGHT, MONITOR_LOG_LEVEL)
        self.curr_sess_result = None
        self.curr_print_location = 0
        self.curr_pad_length = 0
        self.curr_order_by_col = None
        self.emergency_sql_ids = []
        self.emergency_pids = []
        self.details_height = self.height + 20 # use the window of emergency module
        self.details_printer = None

    def init(self, begin_x, begin_y, width):
        super().init(begin_x, begin_y, width)
        self.details_printer = None
        if not Config.get("main.daemon"):
            self.details_printer = curses.newpad(self.details_height, self.width)
        self.parse_config(MONITOR_CONFIG)

    def parse_config(self, config_file):
        """
        parse config file for event module
        layout in config file:
            monitor title:monitor width
        """
        if not config_file:
            return

        with open(self.base_path(config_file), 'r') as file:
            for line in file:
                line = line.strip()
                if ':' in line:
                    item, width = line.split(':', 1)
                    self.monitor_item.append(item)
                    self.monitor_width.append(int(width))

    def refresh(self):
        """
        refresh monitored value
        """
        query = """
            SELECT
                substring(sessid FROM '\.(.*)$') AS "sessid",
                SUM(totalsize)/1024/1024 AS "totalsize"
            FROM gs_session_memory_detail
            GROUP BY sessid;
        """
        mem_result = None
        if Config.get("main.dynamic_mem_enable"):
            mem_result = self.execute_query(query)
            if mem_result is None:
                self.logger.error("Exec query failed.")
                return

        query = """
            SELECT unique_sql_id, SUM(n_calls), SUM(n_soft_parse) FROM dbe_perf.statement GROUP BY unique_sql_id;
        """
        statement_result = self.execute_query(query)
        if statement_result is None:
            self.logger.error("Exec query failed.")
            return

        query = """WITH curr_clock_time AS (SELECT * FROM clock_timestamp())
        SELECT
            a.pid,
            a.usename,
            a.application_name,
            a.sessionid,
            a.unique_sql_id,
            a.query,
            (CASE
                WHEN a.query IS NULL OR LENGTH(a.query) = 0 THEN ''
                WHEN a.query ~* '^select.*for\s+update' THEN 'UPDATE'
                WHEN a.query ~* '^select' THEN 'SELECT'
                WHEN a.query ~* '^insert' THEN 'INSERT'
                WHEN a.query ~* '^update' THEN 'UPDATE'
                WHEN a.query ~* '^delete' THEN 'DELETE'
                WHEN a.query ~* '^create' THEN 'CREATE'
                WHEN a.query ~* '^alter' THEN 'ALTER'
                WHEN a.query ~* '^drop' THEN 'DROP'
                ELSE 'OTHER'
            END) AS "OPN",
            (CASE
                WHEN t.block_sessionid IS NULL THEN ''
                ELSE (SELECT pid FROM pg_catalog.pg_stat_get_activity_with_conninfo(NULL) WHERE sessionid = t.block_sessionid)
            END) AS "BLOCKER",
            (CASE
                WHEN a.state = 'active' THEN
                    EXTRACT(HOUR FROM ((SELECT * FROM curr_clock_time) - a.query_start)) * 3600 * 1000000 +
                    EXTRACT(MINUTE FROM ((SELECT * FROM curr_clock_time) - a.query_start)) * 60 * 1000000 +
                    EXTRACT(MICROSECOND FROM ((SELECT * FROM curr_clock_time) - a.query_start))
                ELSE 0
            END) AS "E/T",  --us
            a.state,
            (CASE
                WHEN a.state IS NULL THEN ''
                WHEN a.state NOT LIKE 'idle%' AND (t.wait_status = 'none' OR t.wait_status LIKE '% - %' OR t.wait_status = 'NestLoop' OR t.wait_status = 'create index' OR t.wait_status ~ '^(vacuum|analyze)') THEN 'ON CPU'
                WHEN t.wait_status = 'wait io' THEN 'USR I/O'
                ELSE 'WAITING'
            END) AS "STE",
            t.wait_status AS "EVENT",
            a.client_addr,          -- idx:12, monitor_value_line[15]
            a.client_hostname,      -- idx:13, monitor_value_line[16]
            a.client_port,          -- idx:14, monitor_value_line[17]
            a.datname,              -- idx:15, monitor_value_line[18]
            a.xact_start,           -- idx:16, monitor_value_line[19]
            a.query_start,          -- idx:17, monitor_value_line[20]
            (CASE
                WHEN a.state = 'active' THEN
                    EXTRACT(HOUR FROM ((SELECT * FROM curr_clock_time) - a.xact_start)) * 3600 * 1000000 +
                    EXTRACT(MINUTE FROM ((SELECT * FROM curr_clock_time) - a.xact_start)) * 60 * 1000000 +
                    EXTRACT(MICROSECOND FROM ((SELECT * FROM curr_clock_time) - a.xact_start))
                ELSE 0
            END),                   -- idx:18
            t.wait_event,           -- idx:19
            t.block_sessionid       -- idx:20
        FROM pg_catalog.pg_stat_activity a
            LEFT JOIN pg_thread_wait_status t ON a.sessionid = t.sessionid
        ORDER BY a.state;
        """

        sess_result = self.execute_query(query)
        if sess_result is None:
            self.logger.error("Exec query failed.")
            return

        self.handle_sql_result(mem_result, statement_result, sess_result)

    def handle_sql_result(self, mem_result, statement_result, sess_result):
        tmp_monitor_value = []
        tmp_curr_sess_blocker = []
        # save curr sess result
        self.curr_sess_result = sess_result

        mem_result_dict = dict()
        if mem_result is not None:
            for row in mem_result:
                mem_result_dict[str(row[0])] = round(row[1], 2)

        # calculate soft parse rate
        statement_result_dict = dict()
        for row in statement_result:
            unique_sql_id = row[0]
            n_calls = row[1]
            n_soft_parse = row[2]
            if n_calls != 0:
                statement_result_dict[unique_sql_id] = round((n_soft_parse / n_calls) * 100, 2)
            else:
                statement_result_dict[unique_sql_id] = 0

        for row in sess_result:
            monitor_value_per_line = []
            for col_id, col_value in enumerate(row):
                if col_id == 3:  # find "PGA" in mem_result_dict
                    monitor_value_per_line.append(mem_result_dict.get(str(col_value), 0))
                elif col_id == 5:  # "QUERY"
                    if col_value is not None and col_value != "":
                        monitor_value_per_line.append(col_value.split('\n')[0])
                    else:
                        monitor_value_per_line.append("")
                elif col_id == 7:  # "BLOCKER"
                    if col_value is not None:
                        tmp_curr_sess_blocker.append(col_value)
                    monitor_value_per_line.append(col_value)
                elif col_id == 8:  # "E/T", "us" -> "ms"
                    if col_value is not None and col_value != "":
                        monitor_value_per_line.append(round((col_value / 1000), 2))
                    else:
                        monitor_value_per_line.append(float(0))
                elif col_id == 11:
                    # add "EVENT"
                    monitor_value_per_line.append(col_value)
                    # add "SParse"
                    unique_sql_id = row[4]
                    monitor_value_per_line.append(statement_result_dict.get(unique_sql_id, 0))
                    # add "BLK"
                    monitor_value_per_line.append("")
                    # add session id -> monitor_value_line[14]
                    monitor_value_per_line.append(row[3])
                else:
                    monitor_value_per_line.append(col_value)

            tmp_monitor_value.append(monitor_value_per_line)

        # assign "BLK" and report alarm for block
        if len(tmp_curr_sess_blocker) != 0:
            tmp_monitor_value = self.analyze_block_status(tmp_monitor_value, tmp_curr_sess_blocker)

        # sort
        self.sort_session(tmp_monitor_value)

        with self.lock:
            self.monitor_value = tmp_monitor_value

    def get_session(self):
        return self.curr_sess_result

    def analyze_block_status(self, tmp_monitor_value, tmp_curr_sess_blocker):
        split_line = f"**********************************************************"
        split_line_start = f"{split_line} PRINT BLOCK START {split_line}"
        self.logger.warning(split_line_start)

        # build blocking status map
        blocking_map = {}
        for monitor_value_per_line in tmp_monitor_value:
            pid = monitor_value_per_line[0]
            unique_sql_id = monitor_value_per_line[4]
            query = monitor_value_per_line[5]
            blocker = monitor_value_per_line[7]
            state = monitor_value_per_line[9]
            session_id = monitor_value_per_line[14]
            xact_start = monitor_value_per_line[19]
            query_start = monitor_value_per_line[20]
            if blocker is not None:
                monitor_value_per_line[13] = LOCK_WAITER
                if pid is not None:
                    if pid in tmp_curr_sess_blocker:
                        monitor_value_per_line[13] = LOCK_HOLDER_WAITER
                    if pid != blocker:
                        blocking_map[pid] = blocker
            else:
                if pid is not None and pid in tmp_curr_sess_blocker:
                    monitor_value_per_line[13] = LOCK_HOLDER
                    key = f"BLOCKER_{session_id}"
                    command = f"SELECT pg_terminate_session({pid}, {session_id});"
                    if Config.get("main.support_emergency_command"):
                        value = f"Gausstop检测到锁阻塞，阻塞源头会话ID：{session_id}，线程ID：{pid}，使用以下命令快速查杀会话：{command}"
                    else:
                        value = f"Gausstop检测到锁阻塞，阻塞源头会话ID：{session_id}，线程ID：{pid}"
                    alarm.check_and_report_alarm(self.logger, key, value, True)

            # write to log
            blk = monitor_value_per_line[13]
            if blk != "":
                self.logger.warning(
                    f"BLK: {blk} SESS: {session_id} PID: {pid} BLOCKER: {blocker} STATE: {state} QUERY_START: {query_start} XACT_START: {xact_start} UNIQUE_SQL_ID: {unique_sql_id} QUERY: {query}")

        deadlocks = []
        visited_all = set()  # 全局已访问节点

        def find_cycle(start_pid):
            visited_local = {}
            current = start_pid
            step = 0

            while current in blocking_map:
                if current in visited_local:
                    cycle_start_idx = visited_local[current]

                    cycle = []
                    for node, idx in visited_local.items():
                        if idx >= cycle_start_idx:
                            cycle.append((idx, node))

                    cycle.sort(key=lambda x: x[0])
                    nodes_in_cycle = [node for _, node in cycle]
                    nodes_in_cycle.append(nodes_in_cycle[0])
                    return nodes_in_cycle

                # current already in other rings, stop
                if current in visited_all:
                    return None

                visited_local[current] = step
                step += 1
                current = blocking_map[current]

            return None

        # check each pid
        for pid in blocking_map:
            if pid not in visited_all:
                deadlock = find_cycle(pid)
                if deadlock:
                    deadlocks.append(deadlock)
                    # mark all nodes of deadlock
                    for node in deadlock[:-1]:
                        visited_all.add(node)

        if deadlocks:
            self.logger.warning(f"FOUND {len(deadlocks)} DEADLOCKS")
            for i, deadlock in enumerate(deadlocks, 1):
                for j in range(len(deadlock) - 1):
                    self.logger.warning(f"DEADLOCK[{i}]: {deadlock[j]} -> {deadlock[j + 1]}")

        split_line_end = f"{split_line} PRINT BLOCK END {split_line}"
        self.logger.warning(split_line_end)
        return tmp_monitor_value

    def sort_session(self, monitor_value_list):
        if self.curr_order_by_col is not None:
            if self.curr_order_by_col == 11:
                monitor_value_list.sort(key=lambda x: \
                    "" if x[self.curr_order_by_col] is None else x[self.curr_order_by_col], reverse=True)
            else:
                monitor_value_list.sort(key=lambda x: x[self.curr_order_by_col], reverse=True)

        # sort by "BLK"
        monitor_value_list.sort(key=lambda x: BLK_PRIORITY_MAP.get(x[13], 999))

    # sort by "PGA"
    def refresh_by_pga(self):
        self.curr_order_by_col = 3
        with self.lock:
            self.sort_session(self.monitor_value)

    # sort by "E/T"
    def refresh_by_elapsed_time(self):
        self.curr_order_by_col = 8
        with self.lock:
            self.sort_session(self.monitor_value)

    # sort by "EVENT"
    def refresh_by_event(self):
        self.curr_order_by_col = 11
        with self.lock:
            self.sort_session(self.monitor_value)

    # set by "plan change" emergency module
    def set_trigger_emergency_sql_ids(self, trigger_emergency_sql_ids):
        self.emergency_sql_ids = trigger_emergency_sql_ids

    # set by "cpu full" "io full" "threadpool fool" emergency module
    def set_trigger_emergency_pids(self, trigger_emergency_pids):
        self.emergency_pids = trigger_emergency_pids

    def reset_print_location(self):
        self.curr_print_location = 0
        return

    def get_pad_length(self):
        return self.curr_pad_length

    def terminate_selected_session(self, stdscr):
        selected_index = self.get_selected_location(stdscr)
        if selected_index < 0:
            return

        # terminate confirm
        if not util.terminate_confirm_passed(stdscr):
            return

        monitor_value_line = self.monitor_value[selected_index]
        spid = monitor_value_line[0]
        session_id = monitor_value_line[14]
        self.terminate_session(spid, session_id)

    def terminate_all_sessions(self, stdscr):
        selected_index = self.get_selected_location(stdscr)
        if selected_index < 0:
            return

        # terminate confirm
        if not util.terminate_confirm_passed(stdscr):
            return

        monitor_value_line = self.monitor_value[selected_index]
        unique_sql_id = monitor_value_line[4]
        if unique_sql_id == 0:
            self.logger.error("Cannot terminate the sessions with SQL ID is 0")
            return
        command = constants.TERMINATE_UNLIMITED_SESSIONS_ANONYMOUS_BLOCK.format(unique_sql_id = unique_sql_id)
        self.execute_noreturn_query(command)

    def get_selected_location(self, stdscr):
        cursor_y, cursor_x = stdscr.getyx()
        return cursor_y - self.begin_y - 1 + self.curr_print_location

    def check_highlight_location(self, pageup_or_pagedown, step = MONITOR_HEIGHT):
        """
        When scroll up or scroll down session monitor, check if it's legal and set printer pointer
            return True if the new page pointer is legal
            return False if the new page pointer is illegal
        """
        min_cur_loc = self.curr_print_location + pageup_or_pagedown * step
        if pageup_or_pagedown == -1 and self.curr_print_location == 0 or min_cur_loc >= len(self.monitor_value):
            # out of bound
            self.logger.debug("Printer location out of range.")
            return False
        self.curr_print_location = max(min_cur_loc, 0)
        return True

    def print(self, stdscr):
        """
        print monitored value
        """
        # clear the screen
        super().clear_screen(stdscr)

        # print header
        start_y = 0
        start_x = self.begin_x
        white_bg = None
        if stdscr is not None:
            white_bg = curses.color_pair(2)
        for i, item in enumerate(self.monitor_item):
            self.printer.addstr(start_y, start_x, f"{item}", white_bg)
            start_x += self.monitor_width[i]

        # print monitor value
        start_y = 1
        start_x = self.begin_x
        self.curr_pad_length = 0
        for i, monitor_value_per_line in enumerate(self.monitor_value[self.curr_print_location:]):
            # print limit lines
            if i == (MONITOR_HEIGHT - 1):
                break

            print_attr = None
            if stdscr is not None:
                print_attr = curses.color_pair(1)

                # check lock
                blk = monitor_value_per_line[13]
                if blk == LOCK_WAITER:
                    print_attr = curses.color_pair(6) | curses.A_BOLD
                elif blk == LOCK_HOLDER:
                    print_attr = curses.color_pair(3) | curses.A_BOLD
                elif blk == LOCK_HOLDER_WAITER:
                    print_attr = curses.color_pair(7) | curses.A_BOLD

                # check emergency sql
                spid = monitor_value_per_line[0]
                if len(self.emergency_sql_ids) != 0:
                    unique_sql_id = monitor_value_per_line[4]
                    if unique_sql_id in self.emergency_sql_ids:
                        print_attr = curses.color_pair(5) | curses.A_BOLD
                elif len(self.emergency_pids) != 0:
                    if spid in self.emergency_pids:
                        print_attr = curses.color_pair(5) | curses.A_BOLD

                # check selected line
                cursor_y, cursor_x = stdscr.getyx()
                if self.begin_y + start_y == cursor_y:
                    print_attr = print_attr | curses.A_REVERSE
                    self.printer.addstr(start_y, start_x, " " * (self.width - 1), white_bg)
                    # fix printed selected line not correct format
                    super().print(stdscr)

            # print limited data, some data does not need to be printed
            for idx, item in enumerate(self.monitor_item):
                monitor_value = f"{monitor_value_per_line[idx]}"
                data = monitor_value[:self.monitor_width[idx] - 1:] # truncate too long string
                self.printer.addstr(start_y, start_x, data, print_attr)
                start_x += self.monitor_width[idx]

            # continue to next line
            start_y += 1
            start_x = self.begin_x
            self.curr_pad_length += 1

        # print to screen
        super().print(stdscr)

    def print_string_to_pad(self, stdscr, start_y, start_x, string, attr=None):
        if start_y >= self.height:
            return
        if attr is not None:
            self.printer.addstr(start_y, start_x, string, attr)
        else:
            self.printer.addstr(start_y, start_x, string)

        # print to screen
        super().print(stdscr)
        return start_y + 1

    def print_execute_plan(self, stdscr, session_pid, sql_id):
        new_pad_height = self.details_height
        new_pad = curses.newpad(new_pad_height, self.width)
        origin_printer = self.printer_switch((new_pad_height, new_pad))

        start_y = 0
        start_x = self.begin_x

        # print header
        header_str = "SESSION DETAILS"
        start_y = self.print_string_to_pad(stdscr, start_y, start_x, header_str + " " * (self.width - 1 - len(header_str)), curses.color_pair(2))

        # print runtime plan
        start_y = self.print_string_to_pad(stdscr, start_y, start_x, "[THE RUNTIME PLAN]")
        if session_pid != 0:
            sql_query = f"SELECT * FROM gs_get_explain({session_pid});"
            result = self.execute_query(sql_query)
            if result is None or len(result) == 0 or result[0] is None or len(result[0]) == 0 or result[0][0] is None:
                self.logger.error(f"Exec query {sql_query} failed.")
                start_y = self.print_string_to_pad(stdscr, start_y, start_x, "No recorded query plan in gs_get_explain().")
            else:
                lines = result[0][0].split('\n')[:20]
                for line in lines:
                    start_y = self.print_string_to_pad(stdscr, start_y, start_x, line)

        # print execution plan
        start_y = self.print_string_to_pad(stdscr, start_y, start_x, "[THE STATEMENT HISTORY PLAN]")
        if sql_id != 0:
            sql_query = f"SELECT query_plan FROM dbe_perf.statement_history WHERE unique_query_id = '{sql_id}' ORDER BY start_time DESC LIMIT 1;"
            result = self.execute_query(sql_query)
            if result is None or len(result) == 0 or result[0] is None or len(result[0]) == 0 or result[0][0] is None:
                self.logger.error(f"Exec query {sql_query} failed.")
                start_y = self.print_string_to_pad(stdscr, start_y, start_x, "No recorded query plan in dbe_perf.statement_history.")
            else:
                lines = result[0][0].split('\n')[:20]
                for line in lines:
                    if len(line) != 0:
                        start_y = self.print_string_to_pad(stdscr, start_y, start_x, line)

        # wait
        start_y = self.print_string_to_pad(stdscr, start_y, start_x, "")
        start_y = self.print_string_to_pad(stdscr, start_y, start_x, "Press any key to continue...")
        char = stdscr.getch()
        curses.flushinp()

        # switch to origin printer and refresh screen
        self.printer_switch(origin_printer)
        super().print(stdscr)

    def print_detail_sql_text(self, stdscr, session_id):
        new_pad_height = self.details_height
        new_pad = curses.newpad(new_pad_height, self.width)
        origin_printer = self.printer_switch((new_pad_height, new_pad))

        start_y = 0
        start_x = self.begin_x

        # print header
        header_str = "SESSION DETAILS"
        start_y = self.print_string_to_pad(stdscr, start_y, start_x, header_str + " " * (self.width - 1 - len(header_str)), curses.color_pair(2))

        # print sql text
        start_y = self.print_string_to_pad(stdscr, start_y, start_x, "[THE SQL TEXT]")

        sql_text = self.get_sql_full_text_by_session_id(session_id)
        if sql_text is not None and len(sql_text) != 0:
            for line in sql_text.split('\n'):
                start_y = self.print_string_to_pad(stdscr, start_y, start_x, line)

        # wait
        start_y = self.print_string_to_pad(stdscr, start_y, start_x, "")
        start_y = self.print_string_to_pad(stdscr, start_y, start_x, "Press any key to continue...")
        char = stdscr.getch()
        curses.flushinp()

        # switch to origin printer and refresh screen
        self.printer_switch(origin_printer)
        super().print(stdscr)

    def printer_switch(self, printer_tuple):
        origin_height = self.height
        origin_printer = self.printer
        self.height = printer_tuple[0]
        self.printer = printer_tuple[1]
        return origin_height, origin_printer

    def print_more_details(self, stdscr):
        """
        print more details about the session
        """
        selected_index = self.get_selected_location(stdscr)
        if selected_index < 0:
            return

        # switch to the details printer
        origin_printer = self.printer_switch((self.details_height, self.details_printer))

        def print_string_to_pad(string, attr=None):
            nonlocal start_y
            nonlocal start_x
            if start_y >= self.height:
                return
            if attr is not None:
                self.printer.addstr(start_y, start_x, string, attr)
            else:
                self.printer.addstr(start_y, start_x, string)
            start_y += 1
            # print to screen
            super(type(self), self).print(stdscr)

        def terminate_confirm_passed():
            nonlocal start_y
            result = False
            confirm_str = "Confirm again whether you need to execute the terminate command (y/n): "
            print_string_to_pad(confirm_str)

            while True:
                input_char = stdscr.getch()
                curses.flushinp()

                if input_char in [10, 13]:  # 回车键确认输入 (ASCII 10或13)
                    return result
                elif input_char == ord('y'):
                    result = True
                else:
                    result = False

                self.printer.addstr(start_y - 1, len(confirm_str), chr(input_char))
                super(type(self), self).print(stdscr)

        # set unlimited wait time
        stdscr.timeout(-1)

        while True:
            # clear screen first
            super().clear_screen(stdscr)

            start_y = 0
            start_x = self.begin_x

            # print header
            header_str = "SESSION DETAILS"
            print_string_to_pad(header_str + " " * (self.width - 1 - len(header_str)), curses.color_pair(2))

            # print details
            monitor_value_line = self.monitor_value[selected_index]
            user_name = monitor_value_line[1]
            sql_id = monitor_value_line[4]
            sql_text = monitor_value_line[5][:110]
            session_id = monitor_value_line[14]
            client_addr = monitor_value_line[15]
            client_hostname = monitor_value_line[16]
            client_port = monitor_value_line[17]
            database = monitor_value_line[18]
            xact_start = monitor_value_line[19]
            query_start = monitor_value_line[20]
            print_string_to_pad(f"DATABASE: {database}    USERNAME: {user_name}    CLIENT_ADDR: {client_addr}    CLIENT_PORT: {client_port}    CLIENT_HOSTNAME: {client_hostname}")
            print_string_to_pad(f"SESSION_ID: {session_id}    QUERY_START: {query_start}    XACT_START: {xact_start}")
            print_string_to_pad(f"SQL_ID: {sql_id}    SQL_TEXT: {sql_text}")
            print_string_to_pad("")

            # print blocked tree
            session_pid = monitor_value_line[0]
            start_y, lock_holder, sql_spid_array = self.print_blocked_tree(session_pid, start_y)
            if lock_holder is None:
                print_string_to_pad("")

            print_string_to_pad(f"[SUPPORT COMMANDS]")
            print_string_to_pad(f"  [1] Print the full SQL text")
            print_string_to_pad(f"  [2] Print the execution plan")
            if Config.get("main.support_terminate"):
                print_string_to_pad(f"  [3] Terminate single selected session")
                print_string_to_pad(f"  [4] Terminate part of sessions with same SQL id")
                print_string_to_pad(f"  [5] Terminate all sessions with same SQL id")
            if lock_holder is not None:
                if Config.get("main.support_terminate"):
                    print_string_to_pad(f"  [6] Terminate the blocker session '{lock_holder}'")
                print_string_to_pad(f"  [7] Print the full SQL text of block tree")
            print_string_to_pad(f"  [*] Quit")
            print_string_to_pad("")

            # wait input key
            char = stdscr.getch()
            curses.flushinp()
            if char == ord('1'):
                self.print_detail_sql_text(stdscr, session_id)
            elif char == ord('2'):
                self.print_execute_plan(stdscr, session_pid, sql_id)
            elif char == ord('3') and Config.get("main.support_terminate"):
                if terminate_confirm_passed():
                    self.terminate_session(session_pid, session_id)
            elif char == ord('4') and Config.get("main.support_terminate"):
                if sql_id == 0:
                    print_string_to_pad(f"Cannot terminate the sessions with SQL ID is 0, press any key to continue...")
                    char = stdscr.getch()
                    curses.flushinp()
                    continue
                if terminate_confirm_passed():
                    hint_str = "Input the number of max terminate sessions: "
                    print_string_to_pad(hint_str)
                    stdscr.move(self.begin_y + start_y - 1, len(hint_str))
                    terminate_number = util.get_input_number(stdscr)
                    if terminate_number > 0:
                        anonymous_block = constants.TERMINATE_LIMITED_SESSIONS_ANONYMOUS_BLOCK.format(
                            unique_sql_id=sql_id, max_terminate_count=terminate_number)
                        self.execute_noreturn_query(anonymous_block)
            elif char == ord('5') and Config.get("main.support_terminate"):
                if sql_id == 0:
                    print_string_to_pad(f"Cannot terminate the sessions with SQL ID is 0, press any key to continue...")
                    char = stdscr.getch()
                    curses.flushinp()
                    continue
                if terminate_confirm_passed():
                    command = constants.TERMINATE_UNLIMITED_SESSIONS_ANONYMOUS_BLOCK.format(unique_sql_id=sql_id)
                    self.execute_noreturn_query(command)
            elif char == ord('6') and Config.get("main.support_terminate"):
                if lock_holder is not None and terminate_confirm_passed():
                    if self.terminate_blocker_session(session_pid, lock_holder):
                        print_string_to_pad(
                            f"Terminate the blocked thread '{lock_holder}' succeed, press any key to continue...")
                    else:
                        print_string_to_pad(
                            f"Terminate the blocked thread '{lock_holder}' failed, press any key to continue...")
                    char = stdscr.getch()
                    curses.flushinp()
            elif char == ord('7'):
                if lock_holder is not None:
                    hint_str = "Input the SQL number: "
                    print_string_to_pad(hint_str)
                    stdscr.move(self.begin_y + start_y - 1, len(hint_str))
                    sql_spid_idx = util.get_input_number(stdscr)
                    if sql_spid_idx < len(sql_spid_array):
                        self.print_detail_sql_text(stdscr, sql_spid_array[sql_spid_idx])
            else:
                # clear screen
                super().clear_screen(stdscr)
                # recover to normal wait time
                stdscr.timeout(Config.get("main.interval") * 1000)
                self.printer_switch(origin_printer)
                return

    def get_blockinfo_by_pid(self, target_pid):
        query = f"SELECT * FROM pg_thread_wait_status WHERE tid='{target_pid}';"
        result = self.execute_query(query)
        if result is None:
            self.logger.error(f"Exec query failed: {query}")
            return None

        if len(result) == 0:
            return None
        return result[0]

    def get_blocker_by_pid(self, target_pid):
        query = f"SELECT pid FROM pg_stat_activity WHERE sessionid IN (SELECT block_sessionid FROM pg_thread_wait_status WHERE tid='{target_pid}');"
        result = self.execute_query(query)
        if result is None:
            self.logger.error(f"Exec query failed: {query}")
            return None

        if len(result) == 0:
            return None
        return result[0][0]

    def get_lockinfo_by_locktag(self, locktag):
        query = f"SELECT * FROM pg_lock_status() WHERE locktag='{locktag}';"
        result = self.execute_query(query)
        if result is None:
            self.logger.error(f"Exec query failed: {query}")
            return None

        return result

    def get_lockinfo_by_pid(self, target_pid):
        """
        查询内核中所有等待或者持有目标线程所占有的锁的线程的信息
        """
        query = """
            SELECT * FROM pg_lock_status()
                WHERE locktag IN (SELECT locktag FROM pg_lock_status() WHERE pid = '{pid}' AND granted = true);
        """.format(pid = target_pid)
        result = self.execute_query(query)
        if result is None:
            self.logger.error(f"Exec query failed: {query}")
            return None

        return result

    def get_sql_text_by_pid(self, target_pid):
        for monitor_value_per_line in self.monitor_value:
            pid = monitor_value_per_line[0]
            if pid == target_pid:
                return monitor_value_per_line[5]

    def get_sql_full_text_by_session_id(self, target_session_id):
        for row in self.curr_sess_result:
            session_id = row[3]
            if session_id == target_session_id:
                return row[5]

    def print_blocked_tree(self, target_pid, start_y):
        def print_string_to_pad(string, attr=None, prefix=None):
            nonlocal start_y
            start_x = self.begin_x
            if start_y >= self.height:
                return
            if prefix is not None:
                self.printer.addstr(start_y, start_x, prefix)
                start_x += len(prefix) + 1

            if string is not None:
                if attr is not None:
                    self.printer.addstr(start_y, start_x, string, attr)
                else:
                    self.printer.addstr(start_y, start_x, string)
            start_y += 1

        # print the block tree that blocks the current session
        print_string_to_pad(f"[THE BLOCK TREE]")
        sql_session_id_array = []
        lock_holder = None
        block_info = self.get_blockinfo_by_pid(target_pid)
        if block_info is not None:
            block_sessionid = block_info[14]

            if block_sessionid is not None:
                lock_tag = block_info[12]
                lock_info = self.get_lockinfo_by_locktag(lock_tag)

                if lock_info is not None:
                    lock_waiter = []
                    for row in lock_info:
                        locktype = row[0]  # the position of 'locktype' column in pg_lock_status()
                        pid = row[12]  # the position of 'pid' column in pg_lock_status()
                        session_id = row[13]  # the position of 'sessionid' column in pg_lock_status()
                        mode = row[14]  # the position of 'mode' column in pg_lock_status()
                        granted = row[15]  # the position of 'granted' column in pg_lock_status()
                        if granted is False:
                            waiter = dict()
                            waiter["pid"] = pid
                            waiter["sessionid"] = session_id
                            waiter["mode"] = mode
                            lock_waiter.append(waiter)
                        else:
                            lock_holder = pid
                            sql = self.get_sql_text_by_pid(pid)[:140]
                            print_string_to_pad(f"PID: {pid}  SESSION_ID: {session_id}")
                            print_string_to_pad(f"Lock type: {locktype}  Lock mode: {mode}  Lock tag: {lock_tag}")
                            print_string_to_pad(f"SQL[{len(sql_session_id_array)}]: {sql}")
                            sql_session_id_array.append(session_id)

                    for i, waiter in enumerate(lock_waiter):
                        if i == 5: # the 6th line
                            print_string_to_pad(None, None, f"    |    ")
                            print_string_to_pad("<all %d threads>" % len(lock_waiter), None, f"    |────")
                            break
                        pid = waiter["pid"]
                        mode = waiter["mode"]
                        session_id = waiter["sessionid"]
                        sql = self.get_sql_text_by_pid(pid)[:80]
                        print_attr = curses.color_pair(5) if pid == target_pid else None
                        print_string_to_pad(None, None, f"    |    ")
                        print_string_to_pad(f"PID: {pid}  Lock mode: {mode}  SQL[{len(sql_session_id_array)}]: {sql}", print_attr, f"    |────")
                        sql_session_id_array.append(session_id)
                    # blank line
                    print_string_to_pad(None)

        # print the block tree that is blocked by the current session
        lock_info = self.get_lockinfo_by_pid(target_pid)
        if lock_info is None:
            return start_y, lock_holder, sql_session_id_array

        all_lock_info = dict() # key: locktag
        for row in lock_info:
            lock_record = dict()
            lock_record["locktype"] = row[0]  # the position of 'locktype' column in pg_lock_status()
            lock_record["pid"] = row[12]  # the position of 'pid' column in pg_lock_status()
            lock_record["sessionid"] = row[13]  # the position of 'sessionid' column in pg_lock_status()
            lock_record["mode"] = row[14]  # the position of 'mode' column in pg_lock_status()
            lock_record["granted"] = row[15]  # the position of 'granted' column in pg_lock_status()

            locktag = row[17]  # the position of 'locktag' column in pg_lock_status()
            if locktag not in all_lock_info:
                all_lock_info[locktag] = []
            all_lock_info[locktag].append(lock_record)

        for lock_tag, lock_records in all_lock_info.items():
            lock_holder_record = None
            block_other_thread = False
            for lock_record in lock_records:
                if lock_record["granted"] is False:
                    block_other_thread = True
                else:
                    lock_holder_record = lock_record

            if not block_other_thread:
                continue

            if lock_holder_record is None:
                continue

            if lock_holder is None:
                lock_holder = str(lock_holder_record["pid"])

            sql = self.get_sql_text_by_pid(lock_holder_record["pid"])[:140]
            print_attr = curses.color_pair(5) if lock_holder_record["pid"] == target_pid else None
            print_string_to_pad("PID: " + str(lock_holder_record["pid"]) + "  SESSION_ID: " + str(lock_holder_record["sessionid"]), print_attr)
            print_string_to_pad("Lock type: " + lock_holder_record["locktype"] +
                                "  Lock mode: " + lock_holder_record["mode"] +
                                "  Lock tag: " + lock_tag, print_attr)
            print_string_to_pad(f"SQL[{len(sql_session_id_array)}]: {sql}", print_attr)
            sql_session_id_array.append(lock_holder_record["sessionid"])

            lock_waiter_print_num = 0
            for lock_record in lock_records:
                if lock_record["granted"] is False:
                    if lock_waiter_print_num == 5: # the 6th line
                        print_string_to_pad(None, None, f"    |    ")
                        print_string_to_pad("<all %d threads>" % (len(lock_records) - 1), None, f"    |────")
                        break
                    pid = lock_record["pid"]
                    session_id = lock_record["sessionid"]
                    mode = lock_record["mode"]
                    sql = self.get_sql_text_by_pid(pid)[:80]
                    print_string_to_pad(None, None, f"    |    ")
                    print_string_to_pad(f"PID: {pid}  Lock mode: {mode}  SQL[{len(sql_session_id_array)}]: {sql}", None, f"    |────")
                    lock_waiter_print_num += 1
                    sql_session_id_array.append(session_id)
            # blank line
            print_string_to_pad(None)

        return start_y, lock_holder, sql_session_id_array

    def terminate_blocker_session(self, session_pid, lock_holder):
        self.logger.warning(f"start terminate lock holder: session_pid={session_pid} lock_holder={lock_holder}.")
        if str(session_pid) == str(lock_holder):
            command = f"select pg_terminate_backend({lock_holder});"
            return self.execute_noreturn_query(command)

        blocker = self.get_blocker_by_pid(session_pid)
        if blocker is None or blocker != lock_holder:
            return False

        command = f"select pg_terminate_backend({blocker});"
        return self.execute_noreturn_query(command)