import curses
from datetime import datetime
import threading
import traceback
import time

from .monitor_base import Monitor
from common.config import Config
from common import util

MONITOR_NAME = 'memory'
MONITOR_HEIGHT = 43
MONITOR_LOG_LEVEL = 'WARNING'
MONITOR_CONFIG = "./monitor/memory.cfg"

# emergency mode
EMER_NULL = 0
EMER_DYNAMIC_GLOBAL_MEMORY_FULL = 1
EMER_SESSION_THREAD_MEMORY_FULL = 2


class MemoryMonitor(Monitor):
    def __init__(self):
        super().__init__(MONITOR_NAME, MONITOR_HEIGHT, MONITOR_LOG_LEVEL)
        self.stdscr = None
        self.paused = False
        self.refresh_thread = None
        self.monitor_panels = None
        self.print_to_screen = False
        self.memory_full_type = EMER_NULL

    def init(self, begin_x, begin_y, width):
        super().init(begin_x, begin_y, width)
        self.parse_config(MONITOR_CONFIG)

        # each value of monitor_panels is a dict
        # each dict has 4 keys: "title" "header" "width" "value"
        # each value of dict is an array
        self.monitor_panels = [
            {"title": None, "header": [], "width": [], "value": []},
            {"title": "TOP 5 DYNAMIC GLOBAL MEMORY", "header": [], "width": [], "value": []},
            {"title": "TOP 10 SESSION MEMORY", "header": [], "width": [], "value": []},
            {"title": "TOP 10 THREAD MEMORY", "header": [], "width": [], "value": []}
        ]

        # start refresh thread
        self.refresh_thread = threading.Thread(target=self.wrapper)
        self.refresh_thread.start()

    def stop(self):
        self.logger.warning("The memory monitor refresh thread is starting to exit.")
        self.paused = True
        self.refresh_thread.join()
        self.logger.warning("The memory monitor refresh thread has exited.")

    def get_monitor_panels(self):
        return self.monitor_panels

    def set_memory_full_type(self, memory_full_type):
        self.memory_full_type = memory_full_type

    def wrapper(self):
        while True and not self.paused:
            try:
                # record start time
                start_time = time.perf_counter()

                self.refresh()
                self.print(self.stdscr)

                if self.paused:
                    return

                # calculate sleep time
                elapsed_time = time.perf_counter() - start_time
                sleep_time = max(0, Config.get("main.mem_interval") - elapsed_time)
                if sleep_time > 0:
                    time.sleep(sleep_time)
            except Exception:
                self.logger.error("Memory Monitor Exception Traceback:\n%s",
                                  traceback.format_exc())

    def parse_config(self, config_file):
        """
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

    def refresh_summary_info(self):
        """
            Panel0
        """
        panel = self.monitor_panels[0]
        panel["header"] = self.monitor_item
        panel["width"] = self.monitor_width
        self.monitor_value = []

        curr_time = datetime.now().strftime("%Y-%m-%d %H:%M:%S")

        # default all zero
        monitor_value_per_line = [curr_time, 0, 0, 0, 0, 0, 0, 0, 0]

        query = """SELECT memorytype, memorymbytes FROM pg_catalog.pv_total_memory_detail();"""
        total_memory_detail = self.execute_query(query)
        if total_memory_detail is None:
            self.logger.error("Exec query failed.")
            self.monitor_value.append(monitor_value_per_line)
            panel["value"] = self.monitor_value
            return

        max_process_memory = 0
        process_used_memory = 0
        max_dynamic_memory = 0
        dynamic_used_memory = 0
        max_shared_memory = 0
        shared_used_memory = 0

        for row in total_memory_detail:
            if row[0] == "max_process_memory":
                max_process_memory = row[1]
            elif row[0] == "process_used_memory":
                process_used_memory = row[1]
            elif row[0] == "max_dynamic_memory":
                max_dynamic_memory = row[1]
            elif row[0] == "dynamic_used_memory":
                dynamic_used_memory = row[1]
            elif row[0] == "max_shared_memory":
                max_shared_memory = row[1]
            elif row[0] == "shared_used_memory":
                shared_used_memory = row[1]
            else:
                continue

        if max_process_memory == 0 or max_dynamic_memory == 0 or max_shared_memory == 0:
            self.logger.error("Invalid value, max_process_memory = %d, max_dynamic_memory = %d, max_shared_memory = %d.",
                              max_process_memory, max_dynamic_memory, max_shared_memory)
            self.monitor_value.append(monitor_value_per_line)
            panel["value"] = self.monitor_value
            return

        # calculate percent
        process_used_memory_pct = round(process_used_memory / max_process_memory * 100, 2)
        dynamic_used_memory_pct = round(dynamic_used_memory / max_dynamic_memory * 100, 2)
        shared_used_memory_pct = round(shared_used_memory / max_shared_memory * 100, 2)

        monitor_value_per_line = [curr_time,
                                  max_process_memory, process_used_memory_pct,
                                  max_dynamic_memory, dynamic_used_memory, dynamic_used_memory_pct,
                                  max_shared_memory, shared_used_memory, shared_used_memory_pct]
        self.monitor_value.append(monitor_value_per_line)
        panel["value"] = self.monitor_value

    def calculate_delta(self, reserved_width, data_array):
        col_num = 0
        context_name_length = 0
        for idx, row in enumerate(data_array):
            if idx >= 5:
                break
            col_num += 1
            context_name = row[0]
            context_name_length += len(context_name)
        return int((self.width - 1 - reserved_width - context_name_length) / (col_num - 1))

    @staticmethod
    def panel_add_column(panel, col_width, col_values):
        header = panel["header"]
        width = panel["width"]
        value = panel["value"]

        width.append(col_width)
        for idx, col_value in enumerate(col_values):
            if idx == 0:
                header.append(col_value)
            else:
                value[idx - 1].append(col_value)

    def refresh_dynamic_info(self):
        """
            Panel1
        """
        panel = self.monitor_panels[1]
        panel["header"] = []
        panel["width"] = []
        panel["value"] = [[] for _ in range(2)] # only 2 lines

        query = """
            SELECT
                contextname,
                SUM(totalsize)/1024/1024 AS "TOTAL",
                SUM(freesize)/1024/1024 AS "FREE"
            FROM GS_SHARED_MEMORY_DETAIL
            WHERE totalsize <> 0
            GROUP BY contextname ORDER BY 2 DESC;"""
        shared_memory_detail = self.execute_query(query)
        if shared_memory_detail is None:
            self.logger.error("Exec query failed.")
            self.panel_add_column(panel, 10, ["", "TOTAL", "FREE"])
            self.panel_add_column(panel, 10, ["SUM", 0, 0])
            return

        # calculate width delta
        delta = self.calculate_delta(10 + 10, shared_memory_detail)

        # add first column
        self.panel_add_column(panel, 10, ["", "TOTAL", "FREE"])

        total_size_sum = 0
        free_size_sum = 0
        for row in shared_memory_detail:
            total_size = round(row[1], 2)
            free_size = round(row[2], 2)

            total_size_sum += total_size
            free_size_sum += free_size

        # add "SUM" column
        self.panel_add_column(panel, 10,
                              ["SUM", round(total_size_sum, 2), round(free_size_sum, 2)])

        for idx, row in enumerate(shared_memory_detail):
            total_size = round(row[1], 2)
            free_size = round(row[2], 2)

            if idx < 5:
                delta = 0 if idx == 4 else delta
                context_name = row[0]
                self.panel_add_column(panel, len(context_name) + delta,
                                      [context_name, total_size, free_size])

    @staticmethod
    def panel_append_column(panel, row_id, col_width, col_value):
        header = panel["header"]
        width = panel["width"]
        value = panel["value"]

        if row_id == 0:
            header.append(col_value)
            width.append(col_width)
        else:
            value[row_id - 1].append(col_value)

    def refresh_session_info(self):
        """
            Panel2
        """
        panel = self.monitor_panels[2]
        panel["header"] = []
        panel["width"] = []
        panel["value"] = []

        query = """SELECT substring(sessid FROM '\.(.*)$') AS "sessid",
        threadid, contextname, level, parent, totalsize, freesize, usedsize
        FROM GS_SESSION_MEMORY_CONTEXT;
        """
        session_memory_detail = self.execute_query(query)
        if session_memory_detail is None:
            self.logger.error("Exec query failed.")
            return

        sess_detail_dict = dict()
        context_detail_dict = dict()
        for row in session_memory_detail:
            sessid = row[0]
            if sessid not in sess_detail_dict:
                sess_detail_dict[sessid] = []
            sess_detail_dict[sessid].append(row)

            context_name = row[2]
            if context_name not in context_detail_dict:
                context_detail_dict[context_name] = []
            context_detail_dict[context_name].append(row)

        context_sum_array = []  # 二维数组，内层数组为：[ contextname, sum(totalSize) ]
        for context_name, rows in context_detail_dict.items():
            total_size_sum = 0
            for row in rows:
                total_size = row[5]
                total_size_sum += total_size
            context_sum_array.append([context_name, total_size_sum])
        # sort by total_size_sum desc
        context_sum_array.sort(key=lambda x: x[1], reverse=True)

        sess_sum_array = []  # 二维数组，内层数组为：[ sessid, thread_id, sum(totalSize), sess_context_dict ]
        for sessid, rows in sess_detail_dict.items():
            thread_id = -1
            total_size_sum = 0
            sess_context_dict = dict()
            for row in rows:
                thread_id = row[1]
                context_name = row[2]
                total_size = row[5]
                total_size_mb = round(total_size / 1024 / 1024, 2)
                sess_context_dict[context_name] = total_size_mb
                total_size_sum += total_size
            total_size_sum_mb = round(total_size_sum / 1024 / 1024, 2)
            sess_sum_array.append([sessid, thread_id, total_size_sum_mb, sess_context_dict])
        # sort by total_size_sum desc
        sess_sum_array.sort(key=lambda x: x[2], reverse=True)

        # determine the number of lines
        value_lines = min(len(sess_sum_array), 10)
        panel["value"] = [[] for _ in range(value_lines)]

        # calculate width delta
        delta = self.calculate_delta(20 + 10, context_sum_array)

        # build header
        self.panel_append_column(panel, 0, 20, "SESSION_ID")
        self.panel_append_column(panel, 0, 10, "SUM")
        for idx, context_data in enumerate(context_sum_array):
            if idx >= 5:
                break
            delta = 0 if idx == 4 else delta
            context_name = context_data[0]
            self.panel_append_column(panel, 0, len(context_name) + delta, context_name)

        # fill value
        for idx, sess_data in enumerate(sess_sum_array):
            if idx >= 10:
                break
            self.panel_append_column(panel, idx + 1, 20, sess_data[0]) # SESSION_ID
            self.panel_append_column(panel, idx + 1, 10, sess_data[2]) # SUM

            for header in panel["header"]:
                if header == "SESSION_ID" or header == "SUM":
                    continue
                self.panel_append_column(panel, idx + 1, 0, sess_data[3].get(header, 0))

    def refresh_thread_info(self):
        """
            Panel3
        """
        panel = self.monitor_panels[3]
        panel["header"] = []
        panel["width"] = []
        panel["value"] = []

        query = """SELECT * FROM GS_THREAD_MEMORY_CONTEXT;"""
        thread_memory_detail = self.execute_query(query)
        if thread_memory_detail is None:
            self.logger.error("Exec query failed.")
            return

        thread_detail_dict = dict()
        context_detail_dict = dict()
        for row in thread_memory_detail:
            thread_id_str = row[0] # "timestamp.sessionid"
            thread_id_parts = thread_id_str.split('.')
            thread_id = int(thread_id_parts[1])

            if thread_id not in thread_detail_dict:
                thread_detail_dict[thread_id] = []
            thread_detail_dict[thread_id].append(row)

            context_name = row[3]
            if context_name not in context_detail_dict:
                context_detail_dict[context_name] = []
            context_detail_dict[context_name].append(row)

        context_sum_array = []  # 二维数组，内层数组为：[ contextname, sum(totalsize) ]
        for context_name, rows in context_detail_dict.items():
            total_size_sum = 0
            for row in rows:
                total_size = row[6]
                total_size_sum += total_size
            context_sum_array.append([context_name, total_size_sum])
        # sort by total_size_sum desc
        context_sum_array.sort(key=lambda x: x[1], reverse=True)

        thread_sum_array = []  # 二维数组，内层数组为：[ thread_id, sum(totalsize), thread_context_dict ]
        for thread_id, rows in thread_detail_dict.items():
            total_size_sum = 0
            thread_context_dict = dict()
            for row in rows:
                context_name = row[3]
                total_size = row[6]
                total_size_mb = round(total_size / 1024 / 1024, 2)
                thread_context_dict[context_name] = total_size_mb
                total_size_sum += total_size
            total_size_sum_mb = round(total_size_sum / 1024 / 1024, 2)
            thread_sum_array.append([thread_id, total_size_sum_mb, thread_context_dict])
        # sort by total_size_sum desc
        thread_sum_array.sort(key=lambda x: x[1], reverse=True)

        # determine the number of lines
        value_lines = min(len(thread_sum_array), 10)
        panel["value"] = [[] for _ in range(value_lines)]

        # calculate width delta
        delta = self.calculate_delta(20 + 10, context_sum_array)

        # build header
        self.panel_append_column(panel, 0, 20, "TID")
        self.panel_append_column(panel, 0, 10, "SUM")
        for idx, context_data in enumerate(context_sum_array):
            if idx >= 5:
                break
            delta = 0 if idx == 4 else delta
            context_name = context_data[0]
            self.panel_append_column(panel, 0, len(context_name) + delta, context_name)

        # fill value
        for idx, thread_data in enumerate(thread_sum_array):
            if idx >= 10:
                break
            self.panel_append_column(panel, idx + 1, 20, thread_data[0]) # TID
            self.panel_append_column(panel, idx + 1, 10, thread_data[1]) # SUM

            for header in panel["header"]:
                if header == "TID" or header == "SUM":
                    continue
                self.panel_append_column(panel, idx + 1, 0, thread_data[2].get(header, 0))

    def refresh(self):
        self.refresh_summary_info()
        self.refresh_dynamic_info()

        # check should refresh memory
        if util.should_refresh_memory("memory"):
            self.refresh_session_info()
            self.refresh_thread_info()

    def terminate_session_or_thread(self, stdscr):
        cursor_y, cursor_x = stdscr.getyx()
        selected_index = cursor_y - self.begin_y - 1
        if selected_index < 0:
            return

        # terminate confirm
        if not util.terminate_confirm_passed(stdscr):
            return

        panel2 = self.monitor_panels[2]
        panel3 = self.monitor_panels[3]
        panel2_value = panel2["value"]
        panel3_value = panel3["value"]

        if 9 < selected_index <= 9 + len(panel2_value):
            idx = selected_index - (9 + 1)
            selected_row = panel2_value[idx]
            session_id = selected_row[0]
            self.terminate_session(0, session_id)
        elif (9 + len(panel2_value) + 3 < selected_index
              <= 9 + len(panel2_value) + 3 + len(panel3_value)):
            idx = selected_index - (9 + len(panel2_value) + 3 + 1)
            selected_row = panel3_value[idx]
            spid = selected_row[0]
            self.terminate_backend(spid)

    def print(self, stdscr):
        """
        print monitored value
        """
        # first clear the screen
        super().clear_screen(stdscr)

        # print header
        start_y = 0
        start_x = self.begin_x

        cursor_y = 0
        cursor_x = 0
        white_bg = None
        if stdscr is not None:
            white_bg = curses.color_pair(2)
            cursor_y, cursor_x = stdscr.getyx()

        for panel_idx, panel in enumerate(self.monitor_panels):
            title = panel["title"]
            header = panel["header"]
            width = panel["width"]
            value = panel["value"]

            # print title
            if title is not None:
                self.printer.addstr(start_y, start_x, f"{title}")
                start_y += 1

            # print header
            self.printer.addstr(start_y, start_x, " " * (self.width - 1), white_bg)
            super().print(stdscr)
            for i, item in enumerate(header):
                data = f"{item}"  # change to string type
                data = data[:width[i] - 1:]  # truncate too long string
                self.printer.addstr(start_y, start_x, f"{data}", white_bg)
                start_x += width[i]

            # print value
            start_y += 1
            start_x = self.begin_x
            for i, monitor_value_per_line in enumerate(value):
                attr = None
                if not Config.get("main.daemon"):
                    # default attr
                    attr = curses.color_pair(1)

                    if self.memory_full_type == EMER_DYNAMIC_GLOBAL_MEMORY_FULL and \
                            panel_idx == 1:
                        attr = curses.color_pair(5) | curses.A_BOLD

                    if self.memory_full_type == EMER_SESSION_THREAD_MEMORY_FULL and \
                            (panel_idx == 2 or panel_idx == 3) and \
                            i < 3:
                        attr = curses.color_pair(5) | curses.A_BOLD

                    # check selected line
                    if self.begin_y + start_y + 1 == cursor_y:
                        attr = attr | curses.A_REVERSE
                        self.printer.addstr(start_y, start_x, " " * (self.width - 1), curses.color_pair(2))
                        # fix printed selected line not correct format
                        super().print(stdscr)

                for j, value in enumerate(monitor_value_per_line):
                    data = f"{value}"  # change to string type
                    data = data[:width[j] - 1:]  # truncate too long string
                    self.printer.addstr(start_y, start_x, data, attr)
                    start_x += width[j]

                start_y += 1
                start_x = self.begin_x

            self.printer.addstr(start_y, start_x, "")
            start_y += 1

        # print to screen
        super().print(stdscr)