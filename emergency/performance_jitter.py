from .emergency_base import Emergency
from common.config import Config
from common import alarm, util


MODULE_NAME = 'PerformanceJitter'
MODULE_HEADER = "[EMER02 - PerformanceJitter]"

class PerformanceJitter(Emergency):
    def __init__(self, logger, db_persist):
        super().__init__(MODULE_NAME, MODULE_HEADER, logger, db_persist, Config.get("emergency.performance_jitter.snapshot_persist_number"))
        self.data_dict = {} # key: snap_id, value: dict()
        self.first = True

    def analyze(self):
        # the initial statistical data is inaccurate
        # todo: optimize the os monitor code
        if self.first:
            self.first = False
            return

        # save data for the most recent snapshots
        if len(self.data_dict) == Config.get("emergency.performance_jitter.snapshot_compare_scope"):
            min_key = min(self.data_dict.keys())
            del self.data_dict[min_key]

        if not self.full_session:
            self.logger.warning("missing full session data for jitter analysis")
            return

        # calculate ins_asc
        ins_asc_num = 0
        for session_row in self.full_session:
            if isinstance(session_row, list) and len(session_row) > 9:
                sess_state = session_row[9]
                if sess_state == 'active':
                    ins_asc_num += 1

        if not self.curr_os or not self.curr_instance:
            self.logger.warning("missing OS or Instance data for jitter analysis")
            return

        curr_data = {
            "snap_ts": self.curr_snap_ts,
            "asc": ins_asc_num,
            "cpu": self.curr_os[1], # see %CPU in operating_system.cfg
            "r/s": self.curr_os[3], # see r/s in operating_system.cfg
            "w/s": self.curr_os[4], # see w/s in operating_system.cfg
            "r_await": self.curr_os[7], # see r_await in operating_system.cfg
            "w_await": self.curr_os[8], # see w_await in operating_system.cfg
            "aqu_sz": self.curr_os[11], # see aqu-sz in operating_system.cfg
            "p80": float(self.curr_instance[9]) # see P80(ms) in instance.cfg
        }
        self.data_dict[self.curr_snap_id] = curr_data

        p80_breach_streak = 0
        p80_thresh = Config.get("emergency.performance_jitter.p80_thresh")
        # start analyze continuous performance jitter
        for last_snap_id in sorted(self.data_dict.keys(), reverse=True):
            last_data = self.data_dict[last_snap_id]
            last_p80 = last_data["p80"]

            if last_p80 <= p80_thresh:
                break

            p80_breach_streak += 1
            if p80_breach_streak == Config.get("emergency.performance_jitter.p80_breach_streak"):
                if last_snap_id - 1 in self.data_dict:
                    start_persist_snap_id = last_snap_id - 1
                else:
                    start_persist_snap_id = last_snap_id
                self.trigger_emergency("p80", start_persist_snap_id, self.curr_snap_id)

                key = f"{MODULE_NAME}_p80"
                if not alarm.should_report_alarm(key, False):
                    return

                collector_type = Config.get("emergency.performance_jitter.p80_collector_type")
                if collector_type is None or len(collector_type) == 0 or collector_type == "none":
                    return

                if collector_type == "perf_command":
                    # run perf command
                    command = Config.get("emergency.performance_jitter.p80_alert_execute_command")
                    if command is not None and len(command) > 0:
                        util.run_command_background(self.logger, [command])
                elif collector_type == "system_func":
                    # run system function
                    query = Config.get("emergency.performance_jitter.p80_alert_execute_func")
                    if query is not None and len(query) > 0:
                        util.run_query_background(self.logger, query)
                return

        # start analyze instantaneous performance jitter
        for last_snap_id in sorted(self.data_dict.keys()):
            if last_snap_id == self.curr_snap_id:
                break

            last_data = self.data_dict[last_snap_id]
            last_ins_asc = last_data["asc"]
            last_cpu = last_data["cpu"]
            last_rps = last_data["r/s"]
            last_wps = last_data["w/s"]
            last_r_await = last_data["r_await"]
            last_w_await = last_data["w_await"]
            last_aqu_sz = last_data["aqu_sz"]

            if curr_data["asc"] > (last_ins_asc * Config.get("emergency.performance_jitter.ins_acs_pct_thresh")) and \
                (curr_data["asc"] - last_ins_asc) > Config.get("emergency.performance_jitter.ins_acs_abs_thresh"):
                self.trigger_emergency("asc", last_snap_id, self.curr_snap_id)
                return

            if last_cpu != 0:
                if curr_data["cpu"] > (last_cpu * Config.get("emergency.performance_jitter.os_cpu_pct_thresh")) and \
                    curr_data["cpu"] > Config.get("emergency.performance_jitter.os_cpu_thresh"):
                    self.trigger_emergency("cpu", last_snap_id, self.curr_snap_id)
                    return

            if curr_data["r/s"] != 0 and last_rps != 0:
                if curr_data["r_await"] > (last_r_await * Config.get("emergency.performance_jitter.rw_await_pct_thresh")) and \
                     (curr_data["r_await"] - last_r_await) > Config.get("emergency.performance_jitter.rw_await_abs_thresh"):
                    self.trigger_emergency("r_await", last_snap_id, self.curr_snap_id)
                    return

            if curr_data["w/s"] != 0 and last_wps != 0:
                if curr_data["w_await"] > (last_w_await * Config.get("emergency.performance_jitter.rw_await_pct_thresh")) and \
                    (curr_data["w_await"] - last_w_await) > Config.get("emergency.performance_jitter.rw_await_abs_thresh"):
                    self.trigger_emergency("w_await", last_snap_id, self.curr_snap_id)
                    return

            if curr_data["aqu_sz"] > (last_aqu_sz * Config.get("emergency.performance_jitter.aqu_sz_pct_thresh")) and \
                (curr_data["aqu_sz"] - last_aqu_sz) > Config.get("emergency.performance_jitter.aqu_sz_abs_thresh"):
                self.trigger_emergency("aqu_sz", last_snap_id, self.curr_snap_id)
                return

    def trigger_emergency(self, item, last_snap_id, curr_snap_id):
        self.emergency_triggered = True
        self.start_persist_snap_id = last_snap_id

        last_data = self.data_dict[last_snap_id]
        last_snap_ts = last_data["snap_ts"]
        last_ins_asc = last_data["asc"]
        last_cpu = last_data["cpu"]
        last_r_await = last_data["r_await"]
        last_w_await = last_data["w_await"]
        last_aqu_sz = last_data["aqu_sz"]
        last_p80 = last_data["p80"]

        curr_data = self.data_dict[curr_snap_id]
        curr_snap_ts = curr_data["snap_ts"]
        curr_ins_asc = curr_data["asc"]
        curr_cpu = curr_data["cpu"]
        curr_r_await = curr_data["r_await"]
        curr_w_await = curr_data["w_await"]
        curr_aqu_sz = curr_data["aqu_sz"]
        curr_p80 = curr_data["p80"]

        self.emergency_info.append(
            f"Snapshot:  ID       TIMESTAMP            INS_ACS  CPU%     R_AWAIT  W_AWAIT  AQU_SZ  P80(ms)")
        self.emergency_info.append(
            f"  Prev ->  {last_snap_id:<7}  {last_snap_ts:<}  {last_ins_asc:<7}  {last_cpu:<5}    {last_r_await:<7}  {last_w_await:<7}  {last_aqu_sz:<6}  {last_p80}")
        self.emergency_info.append(
            f"  Curr ->  {curr_snap_id:<7}  {curr_snap_ts:<}  {curr_ins_asc:<7}  {curr_cpu:<5}    {curr_r_await:<7}  {curr_w_await:<7}  {curr_aqu_sz:<6}  {curr_p80}")

        # report alarm
        key = f"{MODULE_NAME}_{item}"
        value = f"Gausstop检测到性能抖动，发生抖动的指标为：{item}，抖动前的值：{last_data[item]}，抖动前的时间：{last_snap_ts}，抖动后的值：{curr_data[item]}"
        alarm.check_and_report_alarm(self.logger, key, value, True)

    def handle_emergency_command(self, stdscr, command, value):
        pass