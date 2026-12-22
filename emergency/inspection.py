import time

from common.config import Config
from common import alarm, util
from datetime import datetime

from .emergency_base import Emergency


MODULE_NAME = 'Inspection'
MODULE_HEADER = "[EMER08 - Inspection]"

STATEMENT_HISTORY_QUERY_SQL = """SELECT count(*) FROM dbe_perf.statement_history WHERE db_name != 'postgres';"""

class Inspection(Emergency):
    def __init__(self, logger, db_persist):
        super().__init__(MODULE_NAME, MODULE_HEADER, logger, db_persist, 0)
        # 巡检项检查函数映射表
        self._check_functions = {
            "ALM-5101260": self._check_process_memory_usage,
            "ALM-5101263": self._check_dynamic_memory_usage,
            "ALM-5101756": self._check_slow_sql,
            "ALM-5023543": self._check_long_transaction,
            "ALM-5101989": self._check_invalid_index,
            "ALM-5102000": self._check_unvacuumed_tables,
            "ALM-5102001": self._check_unanalyzed_tables,
            "ALM-5102006": self._check_lock_wait_ratio,
        }
        self.enabled = False
        self.checks = {}
        # load config
        self._load_config()
        if self.enabled:
            self.logger.info(f"Inspection module initialized with {len(self.checks)} items loaded.")
        else:
            self.logger.info(f"Inspection feature is disabled.")
        # for slow sql check
        self.last_statement_history = None
        if "ALM-5101756" in self.checks:
            self.last_statement_history = self._query_statement_history()

    def _load_config(self):
        # 检查巡检特性总开关
        if Config.get("emergency.inspection.enable"):
            self.enabled = True

        if not self.enabled:
            return

        # 依次检查每个预置的巡检项
        for alarm_id, check_function in self._check_functions.items():
            config_value = Config.get(f"emergency.inspection.{alarm_id.lower()}")
            if config_value is not None:
                parsed = self._parse_check_config(alarm_id, config_value)
                if parsed:
                    name, interval, threshold, check_consecutive = parsed
                    self.checks[alarm_id] = {
                        "alarm_id": alarm_id,
                        "name": name,
                        "interval": interval,
                        "threshold": threshold,
                        "check_consecutive": False if check_consecutive == 0 else True,
                        "func": check_function,
                        "last_check": 0,
                    }
                    self.logger.info(f"Loaded inspection item: {alarm_id} - {name}, interval: {interval}s, threshold: {threshold}, check_consecutive: {check_consecutive}")
                else:
                    self.logger.error(f"Failed to parse configuration for inspection item {alarm_id}: {config_value}")

    def _parse_check_config(self, alarm_id: str, config_value: str):
        try:
            parts = [p.strip() for p in config_value.split(',')]
            if len(parts) != 4:
                self.logger.error(
                    f"Invalid configuration format for inspection item {alarm_id}, expected 4 fields: {config_value}")
                return None

            name = parts[0]
            interval = int(parts[1])
            threshold = float(parts[2])
            check_consecutive = int(parts[3])
            return name, interval, threshold, check_consecutive
        except ValueError as e:
            self.logger.error(f"Failed to parse numeric values for inspection item {alarm_id}: {config_value}, error: {e}")
            return None
        except Exception as e:
            self.logger.error(f"Failed to parse configuration for inspection item {alarm_id}: {config_value}, error: {e}")
            return None

    def _check_process_memory_usage(self):
        if self.curr_memory is not None:
            panel_0 = self.curr_memory[0]
            dynamic_used_memory_pct = panel_0["value"][0][2]  # see memory.cfg
            return dynamic_used_memory_pct, None

        query = """SELECT memorytype, memorymbytes FROM pg_catalog.pv_total_memory_detail();"""
        total_memory_detail = self.execute_query(query)
        if total_memory_detail is None:
            self.logger.error("Query pg_catalog.pv_total_memory_detail failed.")
            return 0, None

        max_process_memory = 0
        process_used_memory = 0
        for row in total_memory_detail:
            if row[0] == "max_process_memory":
                max_process_memory = row[1]
            elif row[0] == "process_used_memory":
                process_used_memory = row[1]
            else:
                continue

        if max_process_memory == 0:
            self.logger.error("Invalid max_process_memory value")
            return 0, None

        # calculate percent
        process_used_memory_pct = round(process_used_memory / max_process_memory * 100, 2)
        return process_used_memory_pct, None

    def _check_dynamic_memory_usage(self):
        if self.curr_memory is not None:
            panel_0 = self.curr_memory[0]
            dynamic_used_memory_pct = panel_0["value"][0][5]  # see memory.cfg
            return dynamic_used_memory_pct, None

        query = """SELECT memorytype, memorymbytes FROM pg_catalog.pv_total_memory_detail();"""
        total_memory_detail = self.execute_query(query)
        if total_memory_detail is None:
            self.logger.error("Query pg_catalog.pv_total_memory_detail failed.")
            return 0, None

        max_dynamic_memory = 0
        dynamic_used_memory = 0
        for row in total_memory_detail:
            if row[0] == "max_dynamic_memory":
                max_dynamic_memory = row[1]
            elif row[0] == "dynamic_used_memory":
                dynamic_used_memory = row[1]
            else:
                continue

        if max_dynamic_memory == 0:
            self.logger.error("Invalid max_dynamic_memory value")
            return 0, None

        # calculate percent
        dynamic_used_memory_pct = round(dynamic_used_memory / max_dynamic_memory * 100, 2)
        return dynamic_used_memory_pct, None

    def _query_statement_history(self):
        statement_history_result = self.execute_query(STATEMENT_HISTORY_QUERY_SQL)
        if statement_history_result is None:
            self.logger.error("Query dbe_perf.statement_history failed.")
        return statement_history_result

    def _check_slow_sql(self):
        if self.last_statement_history is None:
            self.last_statement_history = self._query_statement_history()
            if self.last_statement_history is None:
                return 0, None
        # query current statement_history
        statement_history_result = self._query_statement_history()
        if statement_history_result is None:
            self.last_statement_history = statement_history_result
            return 0, None
        # calculate diff
        slow_sql_diff = statement_history_result[0][0] - self.last_statement_history[0][0]
        self.last_statement_history = statement_history_result
        return slow_sql_diff, None

    def _check_long_transaction(self):
        if self.full_session is None:
            return 0, None

        curr_datetime = datetime.now()
        long_transaction_sessions = 0
        long_transaction_threshold = 120 * 60
        for session_row in self.full_session:
            pid = session_row[0]
            usename = session_row[1]
            sessionid = session_row[3]
            unique_sql_id = session_row[4]
            query = session_row[5]
            state = session_row[9]
            datname = session_row[15]
            xact_start = session_row[16]
            query_start = session_row[17]

            # check xact_start
            if xact_start is None:
                continue
            # check query transaction execute time
            if int((curr_datetime - xact_start.replace(tzinfo=None)).total_seconds()) < long_transaction_threshold:
                continue
            long_transaction_sessions += 1

        return long_transaction_sessions, f"当前长事务数量: {long_transaction_sessions}个"

    def _format_query_result_details(self, result_dict, detail_prefix, column_indices, include_index_name=False):
        """
        通用方法：处理多数据库查询结果，统计数量并生成详情字符串。

        :param result_dict: {db_name: [rows]} 查询结果字典
        :param detail_prefix: 详情字符串的前缀描述 (例如："未做过vacuum的表（db.schema.table）：")
        :param column_indices: tuple/list，对应 [schema_name_idx, rel_name_idx, (optional) index_name_idx]
        :param include_index_name: 是否需要拼接索引名 (用于无效索引检查)
        :return: (count, details_string)
        """
        if result_dict is None:
            return 0, None

        total_count = 0
        item_names = []

        for db_name, rows in result_dict.items():
            for row in rows:
                total_count += 1
                try:
                    schema_name = row[column_indices[0]]
                    rel_name = row[column_indices[1]]

                    if include_index_name and len(column_indices) > 2:
                        index_name = row[column_indices[2]]
                        item_names.append(f"{db_name}.{schema_name}.{rel_name}.{index_name}")
                    else:
                        item_names.append(f"{db_name}.{schema_name}.{rel_name}")
                except IndexError:
                    self.logger.error(f"Row data structure unexpected in db {db_name}: {row}")
                    continue

        # 构建详情字符串
        if item_names:
            details = f"{detail_prefix}{'，'.join(item_names)}"
        else:
            details = f"{detail_prefix}无"

        return total_count, details

    def _check_invalid_index(self):
        query = """SELECT a.schemaname, a.relname, a.indexrelname, b.indisusable, b.indisready, b.indisvalid
            FROM pg_stat_user_indexes a LEFT JOIN pg_index b ON a.indexrelid = b.indexrelid
            WHERE (b.indisusable = 'f' OR b.indisready = 'f' OR b.indisvalid = 'f')
                AND a.schemaname NOT IN (SELECT nspname FROM pg_namespace WHERE nspowner = 10);"""
        result_dict = util.execute_query_on_user_db(self.logger, query)
        if result_dict is None:
            self.logger.error("Query index data failed.")
            return 0, None

        details_prefix = "索引失效的表（db.schema.table.index）："
        return self._format_query_result_details(result_dict, details_prefix, [0, 1, 2], include_index_name=True)

    def _check_unvacuumed_tables(self):
        query = """SELECT * FROM PG_STAT_ALL_TABLES
            WHERE schemaname NOT IN (SELECT nspname FROM PG_NAMESPACE WHERE nspowner = 10) AND last_vacuum IS NULL AND last_autovacuum IS NULL;"""
        result_dict = util.execute_query_on_user_db(self.logger, query)
        if result_dict is None:
            self.logger.error("Query pg_stat_all_tables failed.")
            return 0, None

        details_prefix = "未做过vacuum的表（db.schema.table）："
        return self._format_query_result_details(result_dict, details_prefix, [1, 2], include_index_name=False)

    def _check_unanalyzed_tables(self):
        query = """SELECT * FROM PG_STAT_ALL_TABLES
            WHERE schemaname NOT IN (SELECT nspname FROM PG_NAMESPACE WHERE nspowner = 10) AND last_analyze IS NULL AND last_autoanalyze IS NULL;"""
        result_dict = util.execute_query_on_user_db(self.logger, query)
        if result_dict is None:
            self.logger.error("Query pg_stat_all_tables failed.")
            return 0, None

        details_prefix = "未做过analyze的表（db.schema.table）："
        return self._format_query_result_details(result_dict, details_prefix, [1, 2], include_index_name=False)

    def _check_lock_wait_ratio(self):
        user_sessions_num = 0
        user_wait_sessions_num = 0

        details = "锁等待状态会话列表（waiter -> holder）："
        session_relations = []
        for session_row in self.full_session:
            pid = session_row[0]
            sessionid = session_row[3]
            unique_sql_id = session_row[4]
            query = session_row[5]
            blocker = session_row[7]
            state = session_row[9]
            datname = session_row[15]

            if datname != 'postgres':
                user_sessions_num += 1
                if blocker is not None:
                    user_wait_sessions_num += 1
                    session_relations.append(f"{pid} -> {blocker}")

        if session_relations:
            details += "，".join(session_relations)
        else:
            details += "无"

        lock_wait_ratio = 0
        if user_sessions_num != 0:
            lock_wait_ratio = round(float(user_wait_sessions_num * 100 / user_sessions_num), 2)
        return lock_wait_ratio, details

    def analyze(self):
        if not self.enabled:
            return

        now = time.time()
        for alarm_id, check in self.checks.items():
            # check interval
            if now - check["last_check"] < check["interval"]:
                continue

            value, details = check["func"]()
            check["last_check"] = now

            # check threshold
            if value < check["threshold"]:
                continue

            # report alarm
            alarm_id = check["alarm_id"]
            key = f"{MODULE_NAME}_{alarm_id}"
            value = f"Gausstop巡检告警，巡检项：{check['name']}，巡检间隔：{check['interval']}s，巡检项阈值: {check['threshold']}，巡检项当前值：{value}，详细信息：{details}"
            alarm.check_and_report_alarm(self.logger, key, value, check["check_consecutive"])

    def trigger_emergency(self, item, last_snap_id, curr_snap_id):
        pass

    def handle_emergency_command(self, stdscr, command, value):
        pass