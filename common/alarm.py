import socket
import threading
import time

from collections import defaultdict, deque
from datetime import datetime
from .config import Config

# 记录每个指标的告警上报时间
_last_report_alarm_times = {}

# 记录每个指标的告警发生时间，用于计数
_alarm_occurrences = defaultdict(deque)

# 添加线程锁，防止并发问题
_alarm_lock = threading.RLock()  # 使用可重入锁，防止嵌套调用

_alarm_file_handler = None
_hostname = None

def start_alarm():
    # check alarm file config
    alarm_file = Config.get("alarm.alarm_file")
    if alarm_file is None or len(alarm_file) == 0:
        return

    global _alarm_file_handler
    if _alarm_file_handler is None:
        try:
            _alarm_file_handler = open(alarm_file, 'a', encoding='utf-8')
        except Exception as e:
            raise RuntimeError(f"open alarm file failed: {e}")

    global _hostname
    if _hostname is None:
        _hostname = socket.gethostname()

def stop_alarm():
    global _alarm_file_handler
    if _alarm_file_handler is not None:
        _alarm_file_handler.close()

def should_report_alarm(key, check_consecutive):
    """
    检查是否需要上报告警
    规则：在观察窗口(observation_window)内同一key的告警连续出现report_thresh次则上报，
         上报告警后进入抑制窗口(suppression_window)，抑制窗口内相同告警不会重复上报

    Args:
        key: 告警的唯一标识
        check_consecutive: 是否进行连续次数检查

    Returns:
        bool: True表示需要上报，False表示不需要上报
    """
    global _last_report_alarm_times, _alarm_occurrences

    current_time = time.time()
    observation_window = Config.get("alarm.observation_window")
    report_thresh = Config.get("alarm.report_thresh")
    suppression_window = Config.get("alarm.suppression_window")

    with _alarm_lock:
        # 1. 首先检查是否在抑制窗口内（上次上报告警后的suppression_window时间内）
        last_report_time = _last_report_alarm_times.get(key)
        if last_report_time is not None and current_time - last_report_time < suppression_window:
            return False

        if not check_consecutive:
            _last_report_alarm_times[key] = current_time
            return True

        # 2. 获取或创建该key的告警记录队列
        occurrences = _alarm_occurrences.get(key)
        if occurrences is None:
            occurrences = deque()
            _alarm_occurrences[key] = occurrences

        # 3. 清理超过观察窗口的旧记录
        while occurrences and current_time - occurrences[0] > observation_window:
            occurrences.popleft()

        # 4. 记录本次告警发生时间
        occurrences.append(current_time)

        # 5. 检查观察窗口内是否达到阈值次数
        if len(occurrences) >= report_thresh:
            _last_report_alarm_times[key] = current_time
            occurrences.clear()
            return True

        return False

def clean_expired_keys():
    """
    定期清理超过两个沉默期没有活动的key，防止内存泄漏
    """
    with _alarm_lock:
        suppression_window = Config.get("alarm.suppression_window")
        expire_time = suppression_window * 2  # 2倍沉默期

        current_time = time.time()
        # 1. 清理_last_report_alarm_times
        expired_keys = [
            key for key, report_time in _last_report_alarm_times.items()
            if current_time - report_time > expire_time
        ]
        for key in expired_keys:
            del _last_report_alarm_times[key]

        # 2. 清理_alarm_occurrences
        expired_keys = [
            key for key, occurrences in _alarm_occurrences.items()
            if not occurrences or current_time - occurrences[-1] > expire_time
        ]
        for key in expired_keys:
            del _alarm_occurrences[key]

def check_and_report_alarm(logger, key, value, check_consecutive = True):
    """
    组装告警信息，检查是否需要上报告警（连续次数检查、告警抑制检查），如果需要则上报告警

    :param logger: 打印日志的logger
    :param key: 上报告警的关键字，相同的关键字会在检查时会被视为相同的告警
    :param value: 上报告警的详细信息
    :param check_consecutive: 是否进行连续次数检查
    """
    global _alarm_file_handler
    global _hostname

    date = datetime.now().strftime("%Y-%m-%d %H:%M:%S")
    log_msg = f"[ALARM][{date}][{_hostname}]{value}"

    # log alarm details for troubleshooting
    logger.warning(log_msg)

    # frequency check
    if not should_report_alarm(key.lower(), check_consecutive):
        return

    # start report
    try:
        _alarm_file_handler.write(log_msg + '\n')
        _alarm_file_handler.flush()
    except Exception as e:
        logger.error(f"write alarm file failed: {e}")
        return