from .emergency_base import Emergency
from common.config import Config
from common import alarm, util
import curses
import re

MODULE_NAME = 'CPUFull'
MODULE_HEADER = "[EMER04 - CPUFull] - select the SQL id and press 'k' to terminate timed-out sessions"
FIRST_PERSIST_NUMBER = 120


class CPUFull(Emergency):
    def __init__(self, logger, db_persist):
        super().__init__(MODULE_NAME, MODULE_HEADER, logger, db_persist, FIRST_PERSIST_NUMBER)

    def analyze(self):
        if not self.curr_os or len(self.curr_os) < 2:
            self.logger.error("invalid OS data structure")
            return

        curr_cpu = self.curr_os[1]  # see %CPU in operating_system.cfg
        if curr_cpu < Config.get("emergency.cpu_full.os_cpu_thresh"):
            return

        self.analyze_session('ON CPU', Config.get("emergency.cpu_full.overtime_thresh"))
        self.trigger_emergency(curr_cpu)

    def trigger_emergency(self, curr_cpu):
        if self.sorted_top_sql_dict is None:
            return

        self.emergency_triggered = True
        self.emergency_info.append(f"SQL_ID      ACTIVE_SESS  CPU_PCT  IO_PCT  ANALYZE_CMD           SQL_TEXT")

        top_unique_sql_id = 0
        record_print_num = 0
        for unique_sql_id, value in self.sorted_top_sql_dict.items():
            if record_print_num >= 3:
                break

            if record_print_num == 0:
                top_unique_sql_id = unique_sql_id

            active_session_count = value[0]
            sum_db_time = value[1] if value[1] else 0
            sum_cpu_time = value[2] if value[2] else 0
            sum_data_io_time = value[3] if value[3] else 0
            analyze_cmd = value[4][:20]
            query = value[5][:85]

            cpu_time_pct = 0
            io_time_pct = 0
            if sum_db_time > 0:
                cpu_time_pct = round(float(sum_cpu_time)/sum_db_time * 100, 2)
                io_time_pct = round(float(sum_data_io_time)/sum_db_time * 100, 2)

            self.emergency_info.append(f"{unique_sql_id:<10}  {active_session_count:<11}  {cpu_time_pct:<7}  {io_time_pct:<6}  {analyze_cmd:<20}  {query}")
            record_print_num += 1

        # report alarm
        key = f"{MODULE_NAME}"
        cpu_thresh = Config.get("emergency.cpu_full.os_cpu_thresh")
        overtime_thresh = Config.get("emergency.cpu_full.overtime_thresh")
        if len(self.overtime_sess_list) != 0:
            session_id_str = ','.join(f"'{session_id}'" for session_id in self.overtime_sess_list)
            command = f"SELECT pg_terminate_session(pid, sessionid) FROM pg_stat_activity WHERE sessionid IN ({session_id_str});"
            workload_rule_cmd = util.build_workload_rule_cmd(top_unique_sql_id)
            abort_patch_cmd = util.build_abort_patch_cmd(top_unique_sql_id)

            # print emergency command
            if Config.get("main.support_emergency_command"):
                self.emergency_info.append(f"")
                self.append_split_string(command)
                self.append_split_string(workload_rule_cmd)
                self.append_split_string(abort_patch_cmd)

            if Config.get("main.support_emergency_command"):
                value = (f"Gausstop检测到CPU满，当前CPU利用率：{curr_cpu}%，CPU满阈值：{cpu_thresh}%，"
                         f"使用以下命令快速查杀在事务内执行时间超过{overtime_thresh}ms且当前活跃会话数较多的占用CPU高的会话：{command}，"
                         f"如果查杀异常会话后又不断接入新的请求导致CPU冲高，推荐使用SQL限流命令：{workload_rule_cmd}，"
                         f"极端情况下可以使用Abort Patch阻断SQL的执行，对应命令：{abort_patch_cmd}")
            else:
                value = (f"Gausstop检测到CPU满，当前CPU利用率：{curr_cpu}%，CPU满阈值：{cpu_thresh}%，"
                         f"查杀在事务内执行时间超过{overtime_thresh}ms且当前活跃会话数较多的占用CPU高的会话：{session_id_str}，"
                         f"如果查杀异常会话后又不断接入新的请求导致CPU冲高，推荐使用应用侧的SQL限流功能阻挡新流量进入，"
                         f"极端情况下可以使用Abort Patch阻断SQL的执行")
        else:
            value = f"Gausstop检测到CPU满，当前CPU利用率：{curr_cpu}%，CPU满阈值：{cpu_thresh}%，打开Gausstop查杀占用CPU较多的会话"
        alarm.check_and_report_alarm(self.logger, key, value, True)

    def handle_emergency_command(self, stdscr, command, value):
        # check SQL_ID
        match = re.match(r'^\s*(\d+)', value)
        if match:
            sql_id = match.group(1)
        else:
            self.logger.warning("unable to extract sql id, text: %s", value)
            return

        if command == ord('k'):
            stdscr.addstr("Terminate sessions: [1] all active sessions  [2] top X active sessions  [*] Quit\n", curses.color_pair(5) | curses.A_BOLD)
            # set unlimited wait time
            stdscr.timeout(-1)
            # wait input key
            char = stdscr.getch()
            curses.flushinp()
            # terminate confirm
            if char in (ord('1'), ord('2')):
                if not util.terminate_confirm_passed(stdscr):
                    stdscr.timeout(Config.get("main.interval") * 1000)
                    return
            if char == ord('1'):
                self.terminate_unlimited_sessions_withtime(sql_id, Config.get("emergency.cpu_full.overtime_thresh"))
            elif char == ord('2'):
                stdscr.addstr("Input the number of max terminate sessions: ", curses.color_pair(5) | curses.A_BOLD)
                kill_number = util.get_input_number(stdscr)
                if kill_number > 0:
                    self.terminate_limited_sessions_withtime(sql_id, kill_number, Config.get("emergency.cpu_full.overtime_thresh"))
            # recover to normal wait time
            stdscr.timeout(Config.get("main.interval") * 1000)
            return