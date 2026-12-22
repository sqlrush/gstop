import curses
from datetime import datetime
import re

from common.config import Config
from common import alarm, util
from .emergency_base import Emergency

STATEMENT_QUERY_SQL = """SELECT unique_sql_id, SUM(n_calls), SUM(db_time), SUM(cpu_time)
                    FROM dbe_perf.statement
                    WHERE query !~* '^\s*(start transaction|begin|commit|end)\s*;?\s*$'
                    GROUP BY unique_sql_id;
                    """
UNIQUE_SQL_ID_IDX = 0
N_CALLS_IDX = 1
DB_TIME_IDX = 2
CPU_TIME_IDX = 3
STATEMENT_COL_NUM = 4

MODULE_NAME = 'PlanChange'
MODULE_HEADER = "[EMER01 - PlanChange] - select the line with 'SQL_ID' and press 'k' to terminate abnormal sessions"

class PlanChange(Emergency):
    def __init__(self, logger, db_persist):
        super().__init__(MODULE_NAME, MODULE_HEADER, logger, db_persist, Config.get("emergency.plan_change.snapshot_persist_number"))
        # save first statement result
        statement_result = self.execute_query(STATEMENT_QUERY_SQL)
        if statement_result is None:
            self.logger.error("Query dbe_perf.statement failed.")
            return
        self.last_statement_result = statement_result
        # save init time
        self.last_snap_ts = datetime.now().strftime("%Y-%m-%d %H:%M:%S")

    def analyze(self):
        curr_statement_result = self.execute_query(STATEMENT_QUERY_SQL)
        if curr_statement_result is None:
            self.logger.error("Query dbe_perf.statement failed.")
            return

        # analyze and persist sql/ins info
        curr_analyze_result = self.analyze_statement(curr_statement_result)
        if curr_analyze_result is None:
            self.last_statement_result = curr_statement_result
            self.last_snap_ts = self.curr_snap_ts
            return

        # start analyze
        self.analyze_plan_change(curr_analyze_result)

        # save curr value
        self.last_statement_result = curr_statement_result
        self.last_snap_ts = self.curr_snap_ts

    def analyze_statement(self, curr_statement):
        # calculate time diff
        time_diff = (datetime.strptime(self.curr_snap_ts, "%Y-%m-%d %H:%M:%S").timestamp() -
                     datetime.strptime(self.last_snap_ts, "%Y-%m-%d %H:%M:%S").timestamp())
        if time_diff == 0:
            return None

        analyze_result = dict()
        last_statement_dict = dict()
        if self.last_statement_result is not None:
            for row_value in self.last_statement_result:
                unique_sql_id = row_value[UNIQUE_SQL_ID_IDX]
                last_statement_dict[unique_sql_id] = row_value

        # build active session dict
        active_session_dict = dict()
        for session_row in self.full_session:
            unique_sql_id = session_row[4]
            sess_state = session_row[9]
            if sess_state == 'active':
                if active_session_dict.get(unique_sql_id) is None:
                    active_session_dict[unique_sql_id] = 1
                else:
                    active_session_dict[unique_sql_id] += 1

        curr_cpu = self.curr_os[1] # see %CPU in operating_system.cfg
        for curr_statement_row in curr_statement:
            unique_sql_id = curr_statement_row[UNIQUE_SQL_ID_IDX]

            # find active session record
            curr_sql_acs_cnt = active_session_dict.get(unique_sql_id, 0)

            # find last statement record
            last_statement_row = last_statement_dict.get(unique_sql_id)
            if last_statement_row is None:
                last_statement_row = [0] * STATEMENT_COL_NUM

            # calculate sql_qps
            n_calls_diff = float(curr_statement_row[N_CALLS_IDX] - last_statement_row[N_CALLS_IDX])
            curr_sql_qps = round(float(n_calls_diff) / time_diff, 1)

            # calculate sql_latency/sql_cputime
            if n_calls_diff > 0:
                curr_sql_latency = round(
                    float(curr_statement_row[DB_TIME_IDX] - last_statement_row[DB_TIME_IDX]) / n_calls_diff, 2)
                curr_sql_cputime = round(
                    float(curr_statement_row[CPU_TIME_IDX] - last_statement_row[CPU_TIME_IDX]) / n_calls_diff, 2)
            else:
                curr_sql_latency = 0
                curr_sql_cputime = 0

            # if the number of active sessions and latency of the SQL are both 0,
            # it indicates that the SQL was not executed during the last sampling interval and comparing it with this data is meaningless
            if curr_sql_acs_cnt == 0 and curr_sql_latency == 0:
                continue

            # persist sql info
            sql_info = {
                "db_id": self.db_id,
                "snap_id": self.curr_snap_id,
                "snap_ts": self.curr_snap_ts,
                "unique_sql_id": unique_sql_id,
                "sql_acs_cnt": curr_sql_acs_cnt,
                "sql_latency": curr_sql_latency,
                "sql_cputime": curr_sql_cputime,
                "sql_qps": curr_sql_qps
            }
            self.db_persist.persist_sql_info(sql_info)
            # save sql_info to result dict
            analyze_result[unique_sql_id] = sql_info

        # calculate ins_acs_cnt
        curr_ins_acs_cnt = 0
        for sql_acs_cnt in active_session_dict.values():
            curr_ins_acs_cnt += sql_acs_cnt

        # persist ins info
        ins_info = {
            "db_id": self.db_id,
            "snap_id": self.curr_snap_id,
            "snap_ts": self.curr_snap_ts,
            "ins_acs_cnt": curr_ins_acs_cnt,
            "ins_cpu_utl": curr_cpu
        }
        self.db_persist.persist_ins_info(ins_info)

        # save ins_info to result dict
        analyze_result[0] = ins_info
        return analyze_result

    def analyze_plan_change(self, curr_analyze_result):
        curr_ins_info = curr_analyze_result[0]
        # return directly in the simple case
        if curr_ins_info["ins_cpu_utl"] < Config.get("emergency.plan_change.os_cpu_thresh"):
            self.judge_emergency_sql_recovered(None)
            self.logger.debug("skip simple case, cpu: %d", curr_ins_info["ins_cpu_utl"])
            return

        # handle all sql record
        trigger_emergency_sql_ids = []
        earliest_trigger_emergency_snap_id = 0
        for unique_sql_id, curr_sql_info in curr_analyze_result.items():
            # skip special case, 0 is ins info
            if unique_sql_id == 0:
                continue

            curr_sql_acs_cnt = curr_sql_info["sql_acs_cnt"]
            curr_sql_latency = curr_sql_info["sql_latency"]
            # only SQL statements with a high percentage of active sessions need to be analyzed
            if curr_sql_acs_cnt <= curr_ins_info["ins_acs_cnt"] * Config.get("emergency.plan_change.sql_acs_ins_pct_thresh"):
                continue

            # check whether the emergency has been triggered
            emergency_sql_info_snaps = self.db_persist.get_emergency_sql_info_snap(self.db_id, unique_sql_id)
            if emergency_sql_info_snaps is not None and len(emergency_sql_info_snaps) > 0:
                sql_info_snap = emergency_sql_info_snaps[0]  # must only one un-recovered record
                last_snap_id = sql_info_snap[1]
                last_sql_acs_cnt = sql_info_snap[4]
                last_sql_latency = sql_info_snap[5]
                self.logger.debug(
                    "compare with emergency snapshots, unique_sql_id: %d, snap_id: (%d, %d), sql_acs_cnt: (%d, %d), sql_latency: (%d, %d), ins_acs_cnt: %d",
                    unique_sql_id, curr_ins_info["snap_id"], last_snap_id, curr_sql_acs_cnt, last_sql_acs_cnt,
                    curr_sql_latency, last_sql_latency, curr_ins_info["ins_acs_cnt"])

                # check sql acs cnt
                if curr_sql_acs_cnt <= max(last_sql_acs_cnt + Config.get("emergency.plan_change.sql_acs_abs_thresh"),
                                           last_sql_acs_cnt * Config.get("emergency.plan_change.sql_acs_pct_thresh")):
                    continue

                # check sql latency
                if curr_sql_latency != 0 and curr_sql_latency <= last_sql_latency * Config.get("emergency.plan_change.sql_latency_pct_thresh"):
                    continue

                # trigger emergency
                trigger_emergency_sql_ids.append(unique_sql_id)
                if (earliest_trigger_emergency_snap_id == 0 or
                        last_snap_id < earliest_trigger_emergency_snap_id):
                    earliest_trigger_emergency_snap_id = last_snap_id
                self.trigger_emergency(curr_ins_info, curr_sql_info, sql_info_snap, True)

                # analyze next
                continue

            # check whether an emergency needs to be triggered
            sql_info_snaps = self.db_persist.get_sql_info_snap(self.db_id, curr_ins_info["snap_id"], unique_sql_id)
            if sql_info_snaps is None:
                self.logger.warning("Query sql snap return None, unique_sql_id: %d", unique_sql_id)
                continue

            for sql_info_snap in sql_info_snaps:
                db_id = sql_info_snap[0]
                last_snap_id = sql_info_snap[1]
                last_snap_ts = sql_info_snap[2]
                last_sql_acs_cnt = sql_info_snap[4]
                last_sql_latency = sql_info_snap[5]
                last_sql_cputime = sql_info_snap[6]
                last_sql_qps = sql_info_snap[7]

                self.logger.debug(
                    "compare with previous snapshots, unique_sql_id: %d, snap_id: (%d, %d), sql_acs_cnt: (%d, %d), sql_latency: (%d, %d), ins_acs_cnt: %d",
                    unique_sql_id, curr_ins_info["snap_id"], last_snap_id, curr_sql_acs_cnt, last_sql_acs_cnt,
                    curr_sql_latency, last_sql_latency, curr_ins_info["ins_acs_cnt"])

                # check sql acs cnt
                if curr_sql_acs_cnt <= max(last_sql_acs_cnt + Config.get("emergency.plan_change.sql_acs_abs_thresh"),
                                           last_sql_acs_cnt * Config.get("emergency.plan_change.sql_acs_pct_thresh")):
                    continue

                # check sql latency
                if curr_sql_latency <= last_sql_latency * Config.get("emergency.plan_change.sql_latency_pct_thresh"):
                    continue

                # persist emergency sql info
                emergency_sql_info = {
                    "db_id": db_id,
                    "snap_id": last_snap_id,
                    "snap_ts": last_snap_ts,
                    "unique_sql_id": unique_sql_id,
                    "sql_acs_cnt": last_sql_acs_cnt,
                    "sql_latency": last_sql_latency,
                    "sql_cputime": last_sql_cputime,
                    "sql_qps": last_sql_qps,
                    "emergency_ts": curr_ins_info["snap_ts"],
                    "recovered": False
                }
                self.db_persist.persist_emergency_sql_info(emergency_sql_info)

                # trigger emergency
                trigger_emergency_sql_ids.append(unique_sql_id)
                if (earliest_trigger_emergency_snap_id == 0 or
                        last_snap_id < earliest_trigger_emergency_snap_id):
                    earliest_trigger_emergency_snap_id = last_snap_id
                self.trigger_emergency(curr_ins_info, curr_sql_info, sql_info_snap, False)

                # analyze next
                break

        self.emergency_sql_ids = trigger_emergency_sql_ids
        # save snap_id only when earliest_trigger_emergency_snap_id is a valid id
        if earliest_trigger_emergency_snap_id != 0:
            self.start_persist_snap_id = earliest_trigger_emergency_snap_id
        # recover SQL records that are not triggered by emergency
        self.judge_emergency_sql_recovered(trigger_emergency_sql_ids)

    def judge_emergency_sql_recovered(self, trigger_emergency_sql_ids):
        emergency_sql_info_snaps = self.db_persist.get_emergency_sql_unrecovered(self.db_id)
        if emergency_sql_info_snaps is None:
            return

        for emergency_sql_info_snap in emergency_sql_info_snaps:
            snap_id = emergency_sql_info_snap[1]
            unique_sql_id = emergency_sql_info_snap[3]
            emergency_ts = emergency_sql_info_snap[8]
            # the type of emergency_ts is datetime.datetime in the database and string in the memory storage
            if type(emergency_ts) == str:
                time_diff = (datetime.strptime(self.last_snap_ts, "%Y-%m-%d %H:%M:%S").timestamp() -
                             datetime.strptime(emergency_ts, "%Y-%m-%d %H:%M:%S").timestamp())
            else:
                time_diff = datetime.strptime(self.last_snap_ts, "%Y-%m-%d %H:%M:%S").timestamp() - emergency_ts.timestamp()

            # if the time since the last emergency trigger exceeds observation time, then mark recovered
            if time_diff < Config.get("emergency.plan_change.observation_time"):
                continue

            if trigger_emergency_sql_ids is None or (
                    trigger_emergency_sql_ids is not None and unique_sql_id not in trigger_emergency_sql_ids):
                self.db_persist.update_emergency_sql_recovered(self.db_id, snap_id, unique_sql_id)

                emergency_ts_str = emergency_ts if type(emergency_ts) == str else emergency_ts.strftime("%Y-%m-%d %H:%M:%S")
                self.logger.info("Plan change recovered: db_id = %d, snap_id = %d, unique_sql_id = %d, emergency_ts = %s",
                                 self.db_id, snap_id, unique_sql_id,emergency_ts_str)

    def trigger_emergency(self, ins_info, sql_info, sql_info_snap, has_triggered):
        """
            ins_info: 当前时刻的实例级信息
            sql_info: 当前时刻触发应急预案的sql信息，是一个字典，以key的形式访问
            sql_info_snap: 触发应急预案的sql的历史快照数据，是一个数组，以下标形式访问
            has_triggered: 是否已经触发过应急
        """
        self.emergency_triggered = True

        db_id = sql_info_snap[0]
        snap_id = sql_info_snap[1]
        snap_ts_record = sql_info_snap[2]
        # the type of snap_ts is datetime.datetime in the database and string in the memory storage
        snap_ts = snap_ts_record if type(snap_ts_record) == str else snap_ts_record.strftime("%Y-%m-%d %H:%M:%S")
        unique_sql_id = sql_info_snap[3]
        sql_acs_cnt = sql_info_snap[4]
        sql_latency = sql_info_snap[5]
        sql_cputime = sql_info_snap[6]
        sql_qps = sql_info_snap[7]

        # get history ins info snap
        ins_info_snap = self.db_persist.get_ins_info_snap(db_id, snap_id)
        if ins_info_snap is None:
            self.logger.error("Query ins snap failed, db_id: %d, snap_id: %d", db_id, snap_id)
            return
        ins_acs_cnt = ins_info_snap[0][3]
        ins_cpu_utl = ins_info_snap[0][4]

        sql_text = None
        for session in self.full_session:
            sess_unique_sql_id = session[4]
            if sess_unique_sql_id == unique_sql_id:
                sql_text = session[5]
                break

        # make analyze command
        analyze_command = None
        pattern = r'(?:FROM|UPDATE|INSERT\s+INTO|DELETE\s+FROM)\s+([\w\.]+)'
        match = re.search(pattern, sql_text, re.IGNORECASE)
        if match:
            table_name = match.group(1)
            self.logger.debug("table name: %s", table_name)
            analyze_command = 'ANALYZE ' + table_name + ';'
        else:
            self.logger.error("unable to extract table name, sql: %s", sql_text)

        if sql_text is not None:
            sql_text = sql_text.split('\n')[0]

        curr_snap_id = ins_info["snap_id"]
        curr_ins_cpu_utl = ins_info["ins_cpu_utl"]
        curr_ins_acs_cnt = ins_info["ins_acs_cnt"]
        curr_sql_acs_cnt = sql_info["sql_acs_cnt"]
        curr_sql_latency = sql_info["sql_latency"]
        curr_sql_cputime = sql_info["sql_cputime"]
        curr_sql_qps = sql_info["sql_qps"]

        self.logger.warning(
            "Plan change triggered: has_triggered = %d, unique_sql_id = %d, snap_id = (%d, %d), sql_acs_cnt = (%d, %d), "
            "sql_latency = (%d, %d), ins_acs_cnt = (%d, %d), ins_cpu_utl = (%d, %d), command = %s, snap_ts = (%s, %s)",
            has_triggered, unique_sql_id,
            curr_snap_id, snap_id,
            curr_sql_acs_cnt, sql_acs_cnt,
            curr_sql_latency, sql_latency,
            curr_ins_acs_cnt, ins_acs_cnt,
            curr_ins_cpu_utl, ins_cpu_utl,
            analyze_command,
            self.last_snap_ts, snap_ts)

        sql_acs_pct = round(sql_acs_cnt / ins_acs_cnt, 2)
        curr_sql_acs_pct = round(curr_sql_acs_cnt / curr_ins_acs_cnt, 2)

        if analyze_command is not None:
            self.emergency_info.append("SQL_ID: %d    ANALYZE_CMD: '%s'    SQL_TEXT: %s" % (unique_sql_id, analyze_command, sql_text))
        else:
            self.emergency_info.append("SQL_ID: %d    SQL_TEXT: %s" % (unique_sql_id, sql_text))
        self.emergency_info.append(
            f"Snapshot:  ID       TIMESTAMP            SQL_ACS  INS_ACS  PCT   LATENCY      SQL_CPU      SQL_QPS   INS_CPU%")
        self.emergency_info.append(
            f"  Prev ->  {snap_id:<7}  {snap_ts:<}  {sql_acs_cnt:<7}  {ins_acs_cnt:<7}  {sql_acs_pct:<4}  {sql_latency:<11}  {sql_cputime:<11}  {sql_qps:<8}  {ins_cpu_utl:<7}")
        self.emergency_info.append(
            f"  Curr ->  {curr_snap_id:<7}  {self.last_snap_ts:<}  {curr_sql_acs_cnt:<7}  {curr_ins_acs_cnt:<7}  {curr_sql_acs_pct:<4}  {curr_sql_latency:<11}  {curr_sql_cputime:<11}  {curr_sql_qps:<8}  {curr_ins_cpu_utl:<7}")

        terminate_command = f"SELECT pg_terminate_session(pid, sessionid) FROM pg_stat_activity WHERE unique_sql_id = {unique_sql_id};"

        # print emergency command
        if Config.get("main.support_emergency_command"):
            self.emergency_info.append(f"")
            self.append_split_string(terminate_command)

        # report alarm
        key = f"{MODULE_NAME}_{unique_sql_id}"
        if Config.get("main.support_emergency_command"):
            value = f"Gausstop检测到执行计划跳变，发生执行计划跳变的SQL id：{unique_sql_id}，SQL语句：{sql_text}，使用以下命令更新统计数据：{analyze_command}，快速查杀计划跳变会话：{terminate_command}"
        else:
            value = f"Gausstop检测到执行计划跳变，发生执行计划跳变的SQL id：{unique_sql_id}，SQL语句：{sql_text}，使用以下命令更新统计数据：{analyze_command}"
        alarm.check_and_report_alarm(self.logger, key, value, True)

    def handle_emergency_command(self, stdscr, command, value):
        if command == ord('k'):
            # check SQL_ID
            pattern = r'SQL_ID:\s+(\w+)'
            match = re.search(pattern, value)
            if not match:
                self.logger.warning("unable to extract sql id, text: %s", value)
                return

            emergency_sql_id = match.group(1)
            if int(emergency_sql_id) not in self.emergency_sql_ids:
                return

            curr_pos_y, curr_pos_x = stdscr.getyx()
            # save pos before change pos to emergency header
            save_y = curr_pos_y
            save_x = curr_pos_x
            # set unlimited wait time
            stdscr.timeout(-1)
            # terminate confirm
            if not util.terminate_confirm_passed(stdscr):
                stdscr.timeout(Config.get("main.interval") * 1000)
                return
            stdscr.addstr("Input the number of max terminate sessions: ", curses.color_pair(5) | curses.A_BOLD)
            kill_number = util.get_input_number(stdscr)
            # recover to normal wait time
            stdscr.timeout(Config.get("main.interval") * 1000)
            stdscr.move(save_y, save_x)
            if kill_number > 0:
                self.terminate_limited_sessions(emergency_sql_id, kill_number)