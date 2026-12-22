import curses
import copy
import os
import socket, subprocess, sys
import time
import threading
from abc import ABC, abstractmethod
from common import alarm, log, util
from common.config import Config
from collections import defaultdict
from datetime import datetime
from functools import wraps

class Monitor(ABC):
    def __init__(self, name, height, log_level):
        """
        初始化 Monitor 基类

        Args:
            name (str): 监控器名称
            height (int): 监控器绘制窗口的高度
            log_level (str): 监控器日志级别
        """
        self.name = name
        self.begin_x = 0
        self.begin_y = 0
        self.height = height
        self.width = 0
        self.printer = None
        self.print_to_screen = True
        self.monitor_item = []
        self.monitor_method = []
        self.monitor_value = []
        self.monitor_width = []
        self.dump_data = defaultdict(dict)
        self.logger = log.Logger(name=name, log_file='gstop_app.log', level=log_level)
        self.message_queue = None
        self.execute_query = util.get_execute_query(self.logger)
        self.execute_noreturn_query = util.get_execute_noreturn_query(self.logger)
        self.execute_os_command = util.get_execute_os_command(self.logger)
        # This lock is used to handle concurrent update and print in different threads
        self.lock = threading.Lock()

    def init(self, begin_x, begin_y, width):
        """
        监控器初始化代码

        Args:
            begin_x (int): 监控器绘制窗口起始点x值
            begin_y (int): 监控器绘制窗口起始点y值
            width   (int): 监控器绘制窗口的宽度
        """
        # init printer
        self.begin_x = begin_x
        self.begin_y = begin_y
        self.width = width
        if not Config.get("main.daemon"):
            self.printer = self.create_logged_pad(curses.newpad(self.height, self.width))
        else:
            self.printer = self.create_logged_pad(None)

    @staticmethod
    def base_path(path):
        if getattr(sys, 'frozen', None):
            basedir = sys._MEIPASS
        else:
            basedir = os.path.dirname(__file__)
            path = path.split('/')[-1]
        return os.path.join(basedir, path)

    @abstractmethod
    def parse_config(self, config_file):
        """
        抽象方法：解析监控配置项，子类必须实现

        Args:
            config_file (str): 配置项来源
        """
        pass

    def terminate_session(self, pid, session_id):
        command = f"SELECT pg_terminate_session({pid}, {session_id});"
        self.logger.warning("Exec command: %s", command)
        self.execute_noreturn_query(command)

    def terminate_backend(self, pid):
        command = f"SELECT pg_terminate_backend({pid});"
        self.logger.warning("Exec command: %s", command)
        self.execute_noreturn_query(command)

    @abstractmethod
    def refresh(self):
        """
        抽象方法：刷新监控数据，子类必须实现
        """
        pass

    def check_and_report_alarm(self):
        """
        检查监控指标是否超过阈值，如果超过阈值则上报告警
        """
        for i, item in enumerate(self.monitor_item):
            key = item
            monitor_value = self.monitor_value[i]
            monitor_item_thresh = Config.get(f"alarm.{key.lower()}")
            if monitor_item_thresh is None or monitor_value is None:
                continue
            # SPECIAL CASE
            # 'CONNECTION(c/m)' like '50%(5000/10000)', extract the '50'
            # 'THREADPOOL' like '50%', extract the '50'
            if key == 'CONNECTION(c/m)' or key == 'THREADPOOL':
                monitor_value = float(monitor_value.split('%')[0])
            else:
                monitor_value = float(monitor_value)
            # check threshold
            if monitor_value < monitor_item_thresh:
                continue
            value = f"Gausstop监控指标\"{key}\"超过预先设定的阈值，当前值为：{monitor_value}，阈值为：{monitor_item_thresh}"
            alarm.check_and_report_alarm(self.logger, item, value)

    def clear_screen(self, stdscr, clear_header=True):
        """
        清空屏幕数据

        :param stdscr: 标准屏幕
        :param clear_header: 是否清理Header
        """
        start_y = 0
        start_x = self.begin_x
        if clear_header:
            if not Config.get("main.daemon"):
                self.printer.addstr(start_y, start_x, " " * (self.width - 1), curses.color_pair(2))
            else:
                self.printer.addstr(start_y, start_x, " " * (self.width - 1), None)
            start_y += 1

        for clear_y in range(start_y, self.height):
            self.printer.addstr(clear_y, start_x, " " * (self.width - 1))

        # print to screen
        Monitor.print(self, stdscr)
        # clear dump data
        self.clear_dump_data()

    def print(self, stdscr):
        """
        调用refresh接口向屏幕输出监控数据

        :param stdscr: 标准屏幕
        """
        # use flag to control normal view or memory view
        if not self.print_to_screen:
            return

        if stdscr is not None:
            screen_height, screen_width = stdscr.getmaxyx()
            self.printer.refresh(0, 0,
                                 min(self.begin_y, screen_height - 1),
                                 min(self.begin_x, screen_width - 1),
                                 min(self.begin_y + self.height - 1, screen_height - 1),
                                 min(self.begin_x + self.width - 1, screen_width - 1))

    def create_logged_pad(self, pad):
        def addstr_with_log(y, x, text, *args):
            if pad is not None:
                pad.addstr(y, x, text, *args)
            # save to buffer
            for i, char in enumerate(text):
                self.dump_data[y][x + i] = char

        from types import SimpleNamespace
        logged_pad = SimpleNamespace()

        if pad is not None:
            for attr in dir(pad):
                if not attr.startswith('_'):
                    setattr(logged_pad, attr, getattr(pad, attr))

        # use addstr_with_log instead of original addstr
        logged_pad.addstr = addstr_with_log
        return logged_pad

    def get_monitor_value(self):
        """
        返回监控模块刷新的数据
        """
        return self.monitor_value

    def get_dump_data(self):
        """
        返回监控模块输出到屏幕中的数据，这些数据包含了header、value以及其位置信息，在需要时会持久化到日志中
        """
        return copy.deepcopy(self.dump_data)

    def clear_dump_data(self):
        self.dump_data.clear()

    def set_message_queue(self, queue):
        """
        Function to set message queue for this monitor.
        """
        self.message_queue = queue