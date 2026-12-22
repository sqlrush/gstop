from .monitor_base import Monitor
from common.config import Config

import curses
import re
import time
import threading
import subprocess

MONITOR_NAME = 'instance'
MONITOR_HEIGHT = 2
MONITOR_LOG_LEVEL = 'WARNING'
MONITOR_CONFIG = "./monitor/instance.cfg"
SESSION_ITEMS = ["SN", "AN", "ASC", "ASI", "IDL"]

GET_MAX_CONNECTIONS_SQL = "SHOW max_connections;"

def extract_number(string):
    """
    split INPUT into number and measurement, and store into a list(temporarily NOT in use)
    """
    number_and_measurement = re.findall(r"\d+\.\d+|\d+", string)
    number_len = len(number_and_measurement[0])
    measurement = string[number_len:]
    number_and_measurement.append(measurement)
    return number_and_measurement

def compare_item(item1, item2):
    """
    compare two values with units(temporarily NOT in use)
    RETURN true if item1 >= item2
    """
    measure_list = ['m', 'G', 'T', 'k/s', 'M/s', 'G/t']
    num_and_measure1 = extract_number(item1)
    num_and_measure2 = extract_number(item2)
    num1 = float(num_and_measure1[0])
    num2 = float(num_and_measure2[0])
    if num1 >= num2 and measure_list.index(num_and_measure1[1]) >= measure_list.index(num_and_measure2[1]):
        return True
    else:
        return False

class InsMonitor(Monitor):
    def __init__(self):
        super().__init__(MONITOR_NAME, MONITOR_HEIGHT, MONITOR_LOG_LEVEL)
        self.tmp_value = []
        self.session_result = None
        self.log_width = []
        self.log_item = []
        self.io_record = None
        self.interval = 0
        self.max_connections = 0

    def io_refresher(self, interval):
        rd_col = 0
        wr_col = 0
        io_command = "pidstat -d -p $(ps -ux | grep bin/gaussdb | grep -v grep | awk '{print $2}') %d" % interval
        process = subprocess.Popen(
            io_command,
            shell=True,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            universal_newlines=True
        )
        while True:
            """
            pidstat format like:
            Linux 4.19.90-52.15.v2207.ky10.aarch64 (kwephis33827805) 	06/28/2025 	_aarch64_	(16 CPU)

            04:04:55   UID       PID   kB_rd/s   kB_wr/s kB_ccwr/s iodelay  Command
            04:04:56  1002    290947      0.00      0.00      0.00       0  gaussdb
            04:04:57  1002    290947      0.00    128.00      0.00       0  gaussdb
            """
            return_code = subprocess.Popen.poll(process)
            if return_code is not None:
                # if subprocess terminate, jump out
                self.logger.warning("io refresh thread exit, return code: %d" % return_code)
                break

            line = process.stdout.readline().strip()
            if len(line) == 0:
                continue

            splited_line = line.split()
            if len(splited_line) <= 7:
                continue

            if splited_line[len(splited_line) - 1] == 'Command':
                for col_idx, col_name in enumerate(splited_line):
                    if col_name == 'kB_rd/s':
                        rd_col = col_idx
                    elif col_name == 'kB_wr/s':
                        wr_col = col_idx
                    else:
                        continue
                continue

            self.io_record = round((float(splited_line[rd_col]) + float(splited_line[wr_col])) / 1024, 2)
            time.sleep(interval)

    def init(self, begin_x, begin_y, width):
        super().init(begin_x, begin_y, width)
        self.parse_config(MONITOR_CONFIG)

        self.tmp_value = [0] * len(self.monitor_item)
        self.monitor_value = [0] * len(self.monitor_item)

        show_result = self.execute_query(GET_MAX_CONNECTIONS_SQL)
        if show_result is None:
            raise RuntimeError('Failed to get max connections')
        self.max_connections = int(show_result[0][0])

        # start io refresh thread
        io_thread = threading.Thread(target=self.io_refresher, args=(Config.get("main.interval"),))
        io_thread.daemon = True
        io_thread.start()

    def parse_config(self, config_file):
        """
        parse config file for event module
        layout in config file:
            monitor title:monitor width:monitor sql:monitor shell command
        """
        if not config_file:
            return
        with open(self.base_path(config_file), 'r') as file:
            for line in file:
                line = line.strip()
                if ':' in line:
                    item, width, method, log_item, log_width= line.split(':', 4)
                    self.monitor_item.append(item)
                    self.monitor_width.append(int(width))
                    self.monitor_method.append(method)
                    self.log_item.append(log_item)
                    if log_width != '':
                        self.log_width.append(int(log_width))
                    else:
                        self.log_width.append(0)

    def refresh(self):
        """
        refresh monitored value
        """
        for i in range(len(self.monitor_item)):
            process_data = ""
            # Phase 1：Execute SQL(if the monitor has one)
            if self.monitor_method[i] != "":
                result = self.execute_query(self.monitor_method[i])
                if result is None:
                    self.logger.error(f"Exec query for monitor_item {self.monitor_item[i]} returned None.")
                    return
                if self.monitor_item[i] == "SN":
                    self.session_result = result[0]
                elif self.monitor_item[i] == "THREADPOOL":
                    process_data = result
                else:
                    for row in result:
                        process_data = row[0]

            # Phase 2：handle the process data with python
            if self.monitor_item[i] == "time":
                if self.tmp_value[i] != 0:
                    time_diff = process_data - self.tmp_value[i]
                    self.interval = time_diff.total_seconds()
                self.tmp_value[i] = process_data
            elif self.monitor_item[i] == "P80(ms)" or self.monitor_item[i] == "P95(ms)":
                self.monitor_value[i] = "{:.5g}".format(process_data/1000)
            elif self.monitor_item[i] == "XLOG(kB/s)":
                high_str, low_str = process_data.split('/')
                process_data = (int(high_str, 16) << 32) | int(low_str, 16)
                if self.tmp_value[i] != 0 and process_data >= self.tmp_value[i]:
                    self.monitor_value[i] = round(float(process_data - self.tmp_value[i])/1024/self.interval, 2)
                else:
                    self.monitor_value[i] = 0
                self.tmp_value[i] = process_data
            elif self.monitor_item[i] == "TPS" or self.monitor_item[i] == "QPS":
                if self.tmp_value[i] != 0 and process_data >= self.tmp_value[i]:
                    self.monitor_value[i] = round(float(process_data - self.tmp_value[i])/self.interval, 2)
                else:
                    self.monitor_value[i] = 0
                self.tmp_value[i] = process_data
            elif self.monitor_item[i] == "MBPS":
                self.monitor_value[i] = self.io_record
            elif self.monitor_item[i] == "CONNECTION(c/m)":
                session_num = self.monitor_value[1] # "SN"
                connections_pct = round(float(session_num)/self.max_connections * 100, 2)
                self.monitor_value[i] = f'{connections_pct}%({session_num}/{self.max_connections})'
            elif self.monitor_item[i] == "THREADPOOL":
                actual_num = 0
                idle_num = 0
                # Process worker_info for each group
                for row in process_data:
                    worker_info = row[0]
                    match = re.search(r"actual:\s*(\d+)\s+idle:\s*(\d+)", worker_info)
                    if match:
                        actual_num += int(match.group(1))
                        idle_num += int(match.group(2))
                if actual_num != 0:
                    threadpool_pct = round(float(actual_num - idle_num) / actual_num * 100, 2)
                    self.monitor_value[i] = f'{threadpool_pct}%'
                else:
                    self.monitor_value[i] = None
            elif self.monitor_item[i] in SESSION_ITEMS:
                self.monitor_value[i] = self.session_result[SESSION_ITEMS.index(self.monitor_item[i])]

        # alarm logic
        self.check_and_report_alarm()

    def print(self, stdscr):
        """
        print monitored value
        """
        # send to logger thread
        if self.message_queue:
            self.message_queue.put(("ins", zip(self.log_item[1:], self.monitor_value[1:], self.log_width[1:])))

        # first clear the screen
        super().clear_screen(stdscr)

        # print header
        start_x = 0
        start_y = 0
        white_bg = None
        if stdscr is not None:
            white_bg = curses.color_pair(2)
        for i, item in enumerate(self.monitor_item):
            self.printer.addstr(start_y, start_x, f"{item}", white_bg)
            if len(item) < self.monitor_width[i]:
                self.printer.addstr(start_y, start_x + len(item), ' ' * (self.monitor_width[i] - len(item)), white_bg)
            start_x += self.monitor_width[i]

        # print value
        start_line = 1
        begin_x = self.begin_x
        for i, value in enumerate(self.monitor_value):
            data = f"{value}"
            self.printer.addstr(start_line, begin_x, data)
            if len(data) < self.monitor_width[i]:
                self.printer.addstr(start_line, begin_x + len(data), ' ' * (self.monitor_width[i] - len(data)))
            begin_x += self.monitor_width[i]

        # print to screen
        super().print(stdscr)
