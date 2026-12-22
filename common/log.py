import logging
import logging.handlers
import os
from typing import Optional


class Logger:
    """
    一个灵活的日志记录器，支持控制台和文件输出，可自定义日志格式和级别

    示例用法:
        logger = Logger(name='my_app', log_file='app.log', level='DEBUG')
        logger.debug("调试信息")
        logger.info("普通信息")
        logger.warning("警告信息")
        logger.error("错误信息")
        logger.critical("严重错误")
    """
    # 存储文件路径到handler的映射
    _file_handlers = {}

    def __init__(
            self,
            name: str = "default_logger",
            log_file: Optional[str] = None,
            level: str = "INFO",
            fmt: str = "%(asctime)s.%(msecs)03d - %(name)s - %(levelname)s - %(message)s",
            datefmt: str = "%Y-%m-%d %H:%M:%S",
            max_bytes: int = 10 * 1024 * 1024,  # 10MB
            backup_count: int = 5,
    ):
        """
        初始化日志记录器

        :param name: 日志记录器名称
        :param log_file: 日志文件路径，如果为None则不写入文件
        :param level: 日志级别 (DEBUG, INFO, WARNING, ERROR, CRITICAL)
        :param fmt: 日志格式
        :param datefmt: 日期格式
        :param max_bytes: 日志文件最大大小(字节)
        :param backup_count: 保留的备份文件数量
        """
        self.logger = logging.getLogger(name)
        self.logger.setLevel(level.upper())

        # 避免重复添加handler
        if not self.logger.handlers:
            # 创建格式化器
            formatter = logging.Formatter(fmt=fmt, datefmt=datefmt)

            # 文件handler (如果指定了日志文件)
            if log_file:
                file_handler = self._get_file_handler(
                    log_file, formatter, max_bytes, backup_count
                )
                self.logger.addHandler(file_handler)

    def _get_file_handler(self, log_file, formatter, max_bytes, backup_count):
        """
        获取或创建文件handler，确保同一个文件只创建一个handler
        """
        # 如果已经存在这个文件的handler，直接返回
        if log_file in self._file_handlers:
            return self._file_handlers[log_file]

        # 创建日志目录(如果不存在)
        log_dir = os.path.dirname(log_file)
        if log_dir and not os.path.exists(log_dir):
            os.makedirs(log_dir)

        # 创建新的handler
        file_handler = logging.handlers.RotatingFileHandler(
            filename=log_file,
            maxBytes=max_bytes,
            backupCount=backup_count,
            encoding='utf-8'
        )
        file_handler.setFormatter(formatter)

        # 缓存handler
        self._file_handlers[log_file] = file_handler
        return file_handler

    def debug(self, msg: str, *args, **kwargs):
        """记录调试信息"""
        self.logger.debug(msg, *args, **kwargs)

    def info(self, msg: str, *args, **kwargs):
        """记录普通信息"""
        self.logger.info(msg, *args, **kwargs)

    def warning(self, msg: str, *args, **kwargs):
        """记录警告信息"""
        self.logger.warning(msg, *args, **kwargs)

    def error(self, msg: str, *args, **kwargs):
        """记录错误信息"""
        self.logger.error(msg, *args, **kwargs)

    def critical(self, msg: str, *args, **kwargs):
        """记录严重错误信息"""
        self.logger.critical(msg, *args, **kwargs)

    def exception(self, msg: str, *args, **kwargs):
        """记录异常信息(包含堆栈跟踪)"""
        self.logger.exception(msg, *args, **kwargs)

    def set_level(self, level: str):
        """设置日志级别"""
        self.logger.setLevel(level.upper())


# 提供一个默认的全局日志记录器
default_logger = Logger()
debug = default_logger.debug
info = default_logger.info
warning = default_logger.warning
error = default_logger.error
critical = default_logger.critical
exception = default_logger.exception