from .emergency_base import Emergency
from common.config import Config
from common import alarm
from monitor.memory import EMER_NULL, EMER_DYNAMIC_GLOBAL_MEMORY_FULL, EMER_SESSION_THREAD_MEMORY_FULL


MODULE_NAME = 'MemoryFull'
MODULE_HEADER = "[EMER03 - MemoryFull] - switch to memory monitor panel to analyze"

class MemoryFull(Emergency):
    def __init__(self, logger, db_persist):
        super().__init__(MODULE_NAME, MODULE_HEADER, logger, db_persist, Config.get("emergency.memory_full.snapshot_persist_number"))
        self.memory_full_type = EMER_NULL

    def analyze(self):
        # reset
        self.memory_full_type = EMER_NULL

        if not self.curr_memory:
            return

        if len(self.curr_memory) < 4:
            self.logger.error("invalid memory data structure: insufficient panels")
            return

        panel_0 = self.curr_memory[0]
        panel_1 = self.curr_memory[1]

        dynamic_used_memory = panel_0["value"][0][4] # see memory.cfg
        process_used_memory_pct = panel_0["value"][0][2] # see memory.cfg

        dynamic_header_row = panel_1["header"]
        dynamic_total_row = panel_1["value"][0]
        for idx, value in enumerate(dynamic_header_row):
            if value != "SUM":
                continue

            dynamic_ctx_total = dynamic_total_row[idx] # use "SUM" as "dynamic_used_shrctx"
            if dynamic_ctx_total > dynamic_used_memory * Config.get("emergency.memory_full.dynamic_ctx_pct_thresh") / 100:
                threshold = Config.get("emergency.memory_full.dynamic_ctx_pct_thresh")
                alarm_value = f"Gausstop检测到内存满（全局动态内存），当前动态内存占用{dynamic_used_memory}M，全局动态内存占用{dynamic_ctx_total}M，阈值为{threshold}%"
                self.trigger_emergency(EMER_DYNAMIC_GLOBAL_MEMORY_FULL, alarm_value)
                return

        if process_used_memory_pct > Config.get("emergency.memory_full.process_memory_pct_thresh"):
            threshold = Config.get("emergency.memory_full.process_memory_pct_thresh")
            alarm_value = f"Gausstop检测到内存满（会话和线程），当前内存使用率为{process_used_memory_pct}%，阈值为{threshold}%"
            self.trigger_emergency(EMER_SESSION_THREAD_MEMORY_FULL, alarm_value)

    def trigger_emergency(self, memory_full_type, alarm_value):
        self.emergency_triggered = True
        self.memory_full_type = memory_full_type

        panel_2 = self.curr_memory[2]
        panel_3 = self.curr_memory[3]

        session_id_list = []
        session_memory = "TOP3 SESSION MEMORY (SESSION_ID MEM):"
        value = panel_2["value"]
        for i, monitor_value_per_line in enumerate(value):
            if i < 3:
                session_id = monitor_value_per_line[0]
                sum_mem = monitor_value_per_line[1]
                session_id_list.append(session_id)
                session_memory = f"{session_memory}  [{i+1}] {session_id} {sum_mem}MB"
            else:
                break

        thread_id_list = []
        thread_memory = "TOP3 THREAD MEMORY (THREAD_ID MEM):"
        value = panel_3["value"]
        for i, monitor_value_per_line in enumerate(value):
            if i < 3:
                tid = monitor_value_per_line[0]
                sum_mem = monitor_value_per_line[1]
                thread_id_list.append(tid)
                thread_memory = f"{thread_memory}  [{i+1}] {tid} {sum_mem}MB"
            else:
                break

        self.emergency_info.append(f"{session_memory}")
        self.emergency_info.append(f"{thread_memory}")

        if memory_full_type == EMER_SESSION_THREAD_MEMORY_FULL:
            terminate_session_command = None
            if len(session_id_list) != 0:
                session_id_str = ','.join(f"'{session_id}'" for session_id in session_id_list)
                terminate_session_command = f"SELECT pg_terminate_session(pid, sessionid) FROM pg_stat_activity WHERE sessionid IN ({session_id_str});"
                if Config.get("main.support_emergency_command"):
                    alarm_value = (f"{alarm_value}，"
                                   f"内存占用较高的会话ID以及内存占用大小如下：{session_memory}，"
                                   f"使用以下命令快速查杀内存占用高的会话：{terminate_session_command}")
                else:
                    alarm_value = (f"{alarm_value}，"
                                   f"内存占用较高的会话ID以及内存占用大小如下：{session_memory}")

            terminate_thread_command = None
            if len(thread_id_list) != 0:
                thread_id_str = ','.join(f"'{thread_id}'" for thread_id in thread_id_list)
                terminate_thread_command = f"SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE pid IN ({thread_id_str});"
                if Config.get("main.support_emergency_command"):
                    alarm_value = (f"{alarm_value}，"
                                   f"内存占用较高的线程ID以及内存占用大小如下：{thread_memory}，"
                                   f"使用以下命令快速查杀内存占用高的线程：{terminate_thread_command}")
                else:
                    alarm_value = (f"{alarm_value}，"
                                   f"内存占用较高的线程ID以及内存占用大小如下：{thread_memory}")

            # print emergency command
            if terminate_session_command is not None or terminate_thread_command is not None:
                if Config.get("main.support_emergency_command"):
                    self.emergency_info.append(f"")
                    if terminate_session_command is not None:
                        self.append_split_string(terminate_session_command, "TERMINATE SESSION")
                    if terminate_thread_command is not None:
                        self.append_split_string(terminate_thread_command, "TERMINATE THREAD")

        # report alarm
        key = f"{MODULE_NAME}_{self.memory_full_type}"
        alarm.check_and_report_alarm(self.logger, key, alarm_value, True)

    def handle_emergency_command(self, stdscr, command, value):
        pass