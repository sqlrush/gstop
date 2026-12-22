import re
from abc import ABC, abstractmethod
from datetime import datetime
from common.config import Config
from common import constants, log, util
import os

SESSION_TIME_SQL = """SELECT substring(sessid from '\.(.*)$') AS "sessid", stat_name, value FROM pv_session_time();"""


class Emergency:
    def __init__(self, name, header, logger, db_persist, snapshot_persist_number):
        self.name = name
        self.header = header
        # save args
        self.logger = logger
        self.db_persist = db_persist
        # save db_id
        self.db_id = 0
        # init value
        self.curr_snap_id = 0
        self.curr_snap_ts = 0
        self.curr_db = None
        self.curr_os = None
        self.curr_instance = None
        self.curr_event = None
        self.curr_session = None # processed session data printed on the screen
        self.full_session = None # full session data retrieved by the SQL query
        self.curr_memory = None
        # init emergency info
        self.emergency_triggered = False
        self.emergency_info = []
        self.emergency_sql_ids = []
        self.emergency_pids = []
        # init log persist parameter
        self.need_persist = False
        self.start_persist_snap_id = 0
        self.start_persist_time = None
        self.persist_snap_ids = set()
        self.snapshot_persist_number = snapshot_persist_number
        self.persist_logger = None
        self.session_persist_logger = None
        # init persist log dir
        self.persist_log_dir = Config.get("emergency.emergency_log_base_dir")
        os.makedirs(self.persist_log_dir, exist_ok=True)
        # used by cpu full and io full
        self.sorted_top_sql_dict = None
        self.overtime_sess_list = []
        # used by thread pool full and connections full
        self.whitelist = None
        self.execute_query = util.get_execute_query(self.logger)
        self.execute_noreturn_query = util.get_execute_noreturn_query(self.logger)

    @abstractmethod
    def analyze(self):
        pass

    @abstractmethod
    def handle_emergency_command(self, stdscr, command, value):
        pass

    def append_split_string(self, text, prefix="CMD"):
        width = 140
        for i in range(0, len(prefix) + len(text), width):
            if i == 0:
                self.emergency_info.append(f"{prefix}: {text[i:i + width]}")
            else:
                self.emergency_info.append(f"{text[i:i + width]}")

    def persist_to_log(self, dump_data_array):
        for dump_data in dump_data_array:
            if len(dump_data) == 0:
                continue

            max_y = max(dump_data.keys()) if dump_data else 0
            max_x = max(max(row.keys()) for row in dump_data.values()) if max_y >= 0 else 0

            lines = []
            for y in range(max_y + 1):
                line = []
                if y in dump_data:
                    for x in range(max_x + 1):
                        char = dump_data[y].get(x, ' ')
                        line.append(char)

                lines.append(''.join(line))

            self.persist_logger.info('\n'.join(lines))
            self.persist_logger.info('')

        # split line
        self.persist_logger.info('=' * 150)
        self.persist_logger.info('')

    def persist_session_to_log(self, snap_id, snap_ts, full_session):
        log_header = f"snap_id,snap_ts,pid,session_id,unique_sql_id,state,wait_status,wait_event,block_session,xact_start,xact_start_diff,query_start,query_start_diff"
        self.session_persist_logger.info(log_header)

        # see session.py
        for session_row in full_session:
            pid = session_row[0]
            session_id = session_row[3]
            unique_sql_id = session_row[4]
            query = session_row[5]
            state = session_row[9]
            xact_start = session_row[16]
            xact_start_diff = session_row[18]
            query_start = session_row[17]
            query_start_diff = session_row[8]
            wait_status = session_row[11]
            wait_event = session_row[19]
            block_session = session_row[20]

            log_value = f"{snap_id},{snap_ts},{pid},{session_id},{unique_sql_id},{state},{wait_status},{wait_event},{block_session},{xact_start},{xact_start_diff},{query_start},{query_start_diff}"
            self.session_persist_logger.info(log_value)

        # split line
        self.session_persist_logger.info('=' * 150)

    def persist(self, snapshot_dict):
        if self.emergency_triggered:
            if not self.need_persist: # first trigger
                self.need_persist = True
                self.start_persist_time = datetime.now().strftime("%Y%m%d%H%M%S")
                # save dump data
                log_name = f"gstop_emergency_{self.name}_{self.start_persist_time}"
                log_file_name = os.path.join(self.persist_log_dir,
                                             f"gstop_emergency_{self.name}_{self.start_persist_time}.log")
                self.persist_logger = log.Logger(name=log_name,
                                                 log_file=log_file_name,
                                                 level='INFO',
                                                 fmt="%(message)s",
                                                 max_bytes=(Config.get("emergency.log_file_max_size") * 1024 * 1024))
                # save session data
                session_log_name = f"gstop_emergency_{self.name}_{self.start_persist_time}_session"
                session_log_file_name = os.path.join(self.persist_log_dir,
                                             f"gstop_emergency_{self.name}_{self.start_persist_time}_session.log")
                self.session_persist_logger = log.Logger(name=session_log_name,
                                                 log_file=session_log_file_name,
                                                 level='INFO',
                                                 fmt="%(message)s",
                                                 max_bytes=(Config.get("emergency.log_file_max_size") * 1024 * 1024))
                self.logger.info("Emergency triggered: module = %s, start_persist_snap_id = %d, snapshot_persist_num = %d",
                                 self.name, self.start_persist_snap_id, self.snapshot_persist_number)

        if self.need_persist:
            self.logger.debug("Emergency persist: module = %s, snapshot_persist_num = %d, curr_persist_num = %d",
                             self.name, self.snapshot_persist_number, len(self.persist_snap_ids))
            if len(self.persist_snap_ids) >= self.snapshot_persist_number:
                self.logger.info("Emergency recovered: module = %s, stop persist gstop info", self.name)
                # rename log file
                end_persist_time = datetime.now().strftime("%Y%m%d%H%M%S")
                old_name = os.path.join(self.persist_log_dir, f"gstop_emergency_{self.name}_{self.start_persist_time}.log")
                new_name = os.path.join(self.persist_log_dir, f"gstop_emergency_{self.name}_{self.start_persist_time}_{end_persist_time}.log")

                try:
                    os.rename(old_name, new_name)
                except FileNotFoundError:
                    self.logger.error(f"Rename failed: {old_name} not exists.")
                except FileExistsError:
                    self.logger.error(f"Rename failed: {new_name} already exists.")

                # reset
                self.need_persist = False
                self.start_persist_snap_id = 0
                self.start_persist_time = None
                self.persist_snap_ids.clear()
                self.persist_logger = None
                self.session_persist_logger = None
                return

            for snap_id in sorted(snapshot_dict.keys()):
                if snap_id < self.start_persist_snap_id:
                    continue

                if snap_id in self.persist_snap_ids:
                    continue

                self.persist_snap_ids.add(snap_id)

                dump_data_array = snapshot_dict[snap_id]["dump_data"]
                self.persist_to_log(dump_data_array)

                snap_ts = snapshot_dict[snap_id]["snap_ts"]
                full_session = snapshot_dict[snap_id]["full_session"]
                self.persist_session_to_log(snap_id, snap_ts, full_session)

    def analyze_session(self, target_ste, overtime_thresh):
        # reset old value
        self.sorted_top_sql_dict = None
        self.overtime_sess_list = []

        session_time_result = self.execute_query(SESSION_TIME_SQL)
        if session_time_result is None:
            self.logger.error("Exec query failed.")
            return

        session_time_dict = dict()
        for row in session_time_result:
            sessid = str(row[0])
            if sessid not in session_time_dict:
                session_time_dict[sessid] = []
            session_time_dict[sessid].append([row[1], row[2]])

        # key: unique_sql_id  value: [ active_sess_num, DB_TIME, CPU_TIME, DATA_IO_TIME, analyze cmd, query ]
        top_sql_dict = dict()
        for session_row in self.full_session:
            pid = session_row[0]
            sessionid = str(session_row[3])
            unique_sql_id = session_row[4]
            query = session_row[5]
            state = session_row[9]
            session_ste = session_row[10]
            xact_start = session_row[16]
            xact_run_time = session_row[18]

            if not (state == 'active' and xact_start is not None):
                continue
            if unique_sql_id is None or unique_sql_id == 0:
                continue
            if session_ste != target_ste:
                continue
            # only those exceeding the threshold are included in the statistics
            xact_run_time = round(xact_run_time / 1000, 2) # "us" -> "ms"
            if xact_run_time <= overtime_thresh:
                self.logger.debug("xact runtime too short, xact_run_time: %d, overtime_thresh: %d", xact_run_time, overtime_thresh)
                continue
            self.overtime_sess_list.append(sessionid)
            self.emergency_pids.append(pid)
            if top_sql_dict.get(unique_sql_id) is None:
                top_sql_dict[unique_sql_id] = [0] * 6

                # make analyze command
                pattern = r'(?:FROM|UPDATE|INSERT\s+INTO|DELETE\s+FROM)\s+(?:"[^"]+"|[\w\.]+)'
                match = re.search(pattern, query, re.IGNORECASE)
                if match:
                    table_name = match.group(1)
                    self.logger.debug("table name: %s", table_name)
                    analyze_command = 'ANALYZE ' + table_name + ';'
                else:
                    self.logger.error("unable to extract table name, sql: %s", query)
                    analyze_command = 'None'

                if query is not None:
                    query = query.split('\n')[0]

                top_sql_dict[unique_sql_id][4] = analyze_command
                top_sql_dict[unique_sql_id][5] = query

            top_sql_dict[unique_sql_id][0] += 1
            session_time = session_time_dict.get(sessionid)
            if session_time is not None:
                for session_time_item in session_time:
                    stat_name = session_time_item[0]
                    if stat_name == 'DB_TIME':
                        top_sql_dict[unique_sql_id][1] += session_time_item[1]
                    elif stat_name == 'CPU_TIME':
                        top_sql_dict[unique_sql_id][2] += session_time_item[1]
                    elif stat_name == 'DATA_IO_TIME':
                        top_sql_dict[unique_sql_id][3] += session_time_item[1]

        self.sorted_top_sql_dict = dict(sorted(top_sql_dict.items(), key=lambda item: item[1][0], reverse=True))

    def terminate_session(self, pid, session_id):
        command = f"SELECT pg_terminate_session({pid}, {session_id});"
        self.logger.warning("Exec command: %s", command)
        self.execute_noreturn_query(command)

    def terminate_limited_sessions(self, emergency_sql_id, max_terminate_count):
        anonymous_block = constants.TERMINATE_LIMITED_SESSIONS_ANONYMOUS_BLOCK.format(
            unique_sql_id = emergency_sql_id, max_terminate_count = max_terminate_count)
        self.logger.warning("Exec anonymous: %s", anonymous_block)
        self.execute_noreturn_query(anonymous_block)

    def terminate_limited_sessions_withtime(self, emergency_sql_id, max_terminate_count, timeout_thresh):
        anonymous_block = constants.TERMINATE_LIMITED_SESSIONS_WITHTIME_ANONYMOUS_BLOCK.format(
            unique_sql_id = emergency_sql_id, max_terminate_count = max_terminate_count, timeout_thresh = timeout_thresh)
        self.logger.warning("Exec anonymous: %s", anonymous_block)
        self.execute_noreturn_query(anonymous_block)

    def terminate_unlimited_sessions_withtime(self, emergency_sql_id, timeout_thresh):
        anonymous_block = constants.TERMINATE_UNLIMITED_SESSIONS_WITHTIME_ANONYMOUS_BLOCK.format(
            unique_sql_id = emergency_sql_id, timeout_thresh = timeout_thresh)
        self.logger.warning("Exec anonymous: %s", anonymous_block)
        self.execute_noreturn_query(anonymous_block)

    def terminate_idle_sessions(self):
        if self.whitelist:
            users_str = ','.join(f"'{u}'" for u in self.whitelist)
            query_sql = f"SELECT pg_terminate_session(pid, sessionid) FROM pg_stat_activity WHERE datname != 'postgres' AND state = 'idle' AND usename NOT IN ({users_str});"
        else:
            query_sql = f"SELECT pg_terminate_session(pid, sessionid) FROM pg_stat_activity WHERE datname != 'postgres' AND state = 'idle';"
        self.execute_query(query_sql)

    def terminate_idle_in_xact_sessions(self):
        if self.whitelist:
            users_str = ','.join(f"'{u}'" for u in self.whitelist)
            query_sql = f"SELECT pg_terminate_session(pid, sessionid) FROM pg_stat_activity WHERE datname != 'postgres' AND state = 'idle in transaction' AND usename NOT IN ({users_str});"
        else:
            query_sql = f"SELECT pg_terminate_session(pid, sessionid) FROM pg_stat_activity WHERE datname != 'postgres' AND state = 'idle in transaction';"
        self.execute_query(query_sql)

    def terminate_none_sessions(self):
        if self.whitelist:
            users_str = ','.join(f"'{u}'" for u in self.whitelist)
            query_sql = f"SELECT pg_terminate_session(pid, sessionid) FROM pg_stat_activity WHERE datname != 'postgres' AND state IS NULL AND usename NOT IN ({users_str});"
        else:
            query_sql = f"SELECT pg_terminate_session(pid, sessionid) FROM pg_stat_activity WHERE datname != 'postgres' AND state IS NULL;"
        self.execute_query(query_sql)