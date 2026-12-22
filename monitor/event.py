import curses
from .monitor_base import Monitor

MONITOR_NAME = 'event'
MONITOR_HEIGHT = 7
MONITOR_LOG_LEVEL = 'WARNING'
MONITOR_CONFIG = "./monitor/event.cfg"

class EventMonitor(Monitor):
    def __init__(self):
        super().__init__(MONITOR_NAME, MONITOR_HEIGHT, MONITOR_LOG_LEVEL)
        self.last_total_time = 0
        self.last_cpu_time = 0
        self.last_event_result = None
        self.immediate = True
        self.curr_immediate = True

    def init(self, begin_x, begin_y, width):
        super().init(begin_x, begin_y, width)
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
        # reset curr_immediate flag
        self.curr_immediate = self.immediate

        # refresh event
        self.refresh_event()

    def refresh_event(self):
        tmp_monitor_value = []

        query = """
            SELECT
                (SELECT value FROM GS_INSTANCE_TIME WHERE stat_name = 'CPU_TIME') AS "CPU_TIME",
                event,
                wait,
                total_wait_time,
                avg_wait_time,
                type
            FROM dbe_perf.wait_events
            WHERE event != 'none' AND wait != 0 AND event != 'wait cmd' 
            ORDER BY wait DESC;
            """
        sql_result = self.execute_query(query)
        if sql_result is None:
            self.logger.error("Exec query failed.")
            return

        row_value = sql_result[0] # 1st row
        cur_cpu_time = row_value[0] # 1st col
        cur_total_time = sum(list(zip(*sql_result))[3])
        if cur_total_time == 0 or cur_cpu_time == 0:
            self.logger.error("Invalid total_time: %d or cpu_time: %d.", cur_total_time, cur_cpu_time)
            return

        total_time_diff = 0
        # PCT = CPU_TIME or EVENT_TIME / total_time_diff, which is sum(non idle event_time) + CPU_TIME
        if not self.curr_immediate:
            cpu_time_diff = cur_cpu_time
            total_time_diff = cur_total_time + cur_cpu_time
        else:
            cpu_time_diff = cur_cpu_time - self.last_cpu_time
            total_time_diff = cur_total_time - self.last_total_time + cpu_time_diff

        # add "DB CPU" event
        cpu_time_pct = round(cpu_time_diff / total_time_diff, 4)
        monitor_value_per_line = ["DB CPU", "", cpu_time_diff, "", cpu_time_pct, ""]
        tmp_monitor_value.append(monitor_value_per_line)
        self.logger.debug("total_time: (%d, %d, %d) cpu_time: (%d, %d, %d) cpu_pct: %f",
                          cur_total_time, self.last_total_time, total_time_diff, cur_cpu_time, self.last_cpu_time, cpu_time_diff, cpu_time_pct)

        # save cur value
        self.last_total_time = cur_total_time
        self.last_cpu_time = cur_cpu_time

        # handle other events
        if not self.curr_immediate:
            for row_id, row_value in enumerate(sql_result):
                monitor_value_per_line = []
                for col_id, col_value in enumerate(row_value):
                    if col_id == 0:  # skip "CPU_TIME"
                        continue
                    elif col_id == 4:  # "AVG(us)", add "PCT" after "AVG"
                        monitor_value_per_line.append(col_value)
                        monitor_value_per_line.append(round(monitor_value_per_line[2] / total_time_diff, 2))
                    else:
                        monitor_value_per_line.append(col_value)
                tmp_monitor_value.append(monitor_value_per_line)
        else:
            # build last event result dict for search, use event as key
            last_event_result_dict = dict()
            if self.last_event_result is not None:
                for row_value in self.last_event_result:
                    event_name = row_value[1]
                    last_event_result_dict[event_name] = row_value

            for row_id, row_value in enumerate(sql_result):
                monitor_value_per_line = []
                for col_id, col_value in enumerate(row_value):
                    if col_id == 0:  # skip "CPU_TIME"
                        continue
                    elif col_id == 1 or col_id == 5:  # "EVENT" or "EVENT CLASS"
                        monitor_value_per_line.append(col_value)
                    elif col_id == 2 or col_id == 3:  # "WAITS" or "TIME(us)"
                        event_name = monitor_value_per_line[0]
                        last_event_result_row = last_event_result_dict.get(event_name)
                        if last_event_result_row is None:
                            last_event_result_value = 0
                        else:
                            last_event_result_value = last_event_result_row[col_id]
                        monitor_value_per_line.append(col_value - last_event_result_value)
                    elif col_id == 4:  # "AVG(us)", add "PCT" after "AVG"
                        event_wait = monitor_value_per_line[1]
                        event_time = monitor_value_per_line[2]
                        if event_time <= 0 or event_wait <= 0:
                            monitor_value_per_line.append(0)
                            monitor_value_per_line.append(0)
                        else:
                            monitor_value_per_line.append(round(event_time / event_wait, 2))
                            monitor_value_per_line.append(round(event_time / total_time_diff, 4))
                    else:
                        self.logger.error("Invalid case.")
                tmp_monitor_value.append(monitor_value_per_line)

        # sort by "PCT"
        tmp_monitor_value.sort(key=lambda x: x[4], reverse=True)
        
        with self.lock:
            self.monitor_value = tmp_monitor_value

        # save cur value
        self.last_event_result = sql_result

    def print(self, stdscr):
        """
        print monitored value
        """
        # first clear the screen
        super().clear_screen(stdscr)

        # print header
        start_y = 0
        start_x = self.begin_x
        white_bg = None
        if stdscr is not None:
            white_bg = curses.color_pair(2)

        for i, item in enumerate(self.monitor_item):
            if i == 0: # "EVENT"
                if self.curr_immediate:
                    self.printer.addstr(start_y, start_x, f"{item}(RT)", white_bg)
                else:
                    self.printer.addstr(start_y, start_x, f"{item}(C)", white_bg)
            else:
                self.printer.addstr(start_y, start_x, f"{item}", white_bg)
            start_x += self.monitor_width[i]

        # print value
        start_y = 1
        start_x = self.begin_x
        for i, monitor_value_per_line in enumerate(self.monitor_value):
            # print limit lines
            if i == (MONITOR_HEIGHT - 1):
                break
            for j, value in enumerate(monitor_value_per_line):
                data = f"{value}"
                if j == 4:
                    data = f"{value:.2%}"
                self.printer.addstr(start_y, start_x, data)
                start_x += self.monitor_width[j]
            start_y += 1
            start_x = self.begin_x

        # print to screen
        super().print(stdscr)