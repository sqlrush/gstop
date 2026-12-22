import psycopg2
import time
from functools import wraps
from common import log
from common.config import Config

class Persist:
    def __init__(self, monitor_db_user, monitor_db_port):
        # create logger
        self.logger = log.Logger(name='persist', log_file='gstop_emergency_run.log', level='INFO')
        # create db connection
        self.connection = psycopg2.connect(dbname=Config.get("main.database"), port=monitor_db_port, user=monitor_db_user)
        self.connection.set_session(autocommit=True)
        # create table and sequence
        self.create_table()
        self.create_snap_id_sequence()
        self.persist_sql_info = self.log_slow_function()(self.persist_sql_info)
        self.persist_emergency_sql_info = self.log_slow_function()(self.persist_emergency_sql_info)
        self.persist_ins_info = self.log_slow_function()(self.persist_ins_info)
        self.get_snap_id = self.log_slow_function()(self.get_snap_id)
        self.get_sql_info_snap = self.log_slow_function()(self.get_sql_info_snap)
        self.get_ins_info_snap = self.log_slow_function()(self.get_ins_info_snap)
        self.get_emergency_sql_info_snap = self.log_slow_function()(self.get_emergency_sql_info_snap)
        self.get_emergency_sql_unrecovered = self.log_slow_function()(self.get_emergency_sql_unrecovered)
        self.update_emergency_sql_recovered = self.log_slow_function()(self.update_emergency_sql_recovered)

    def log_slow_function(self):
        def decorator(func):
            @wraps(func)
            def wrapper(*args, **kwargs):
                start_time = time.time()
                result = func(*args, **kwargs)
                elapsed_time = time.time() - start_time
                if elapsed_time > 0.2: # 200ms
                    self.logger.warning(f"Slow func: {func.__name__}  Time used: {elapsed_time:.3f}s  Args: args={args}, kwargs={kwargs}")
                return result
            return wrapper
        return decorator

    def create_table(self):
        # create snap_ins_info table
        query = """
            CREATE TABLE IF NOT EXISTS snap_ins_info (
                db_id           bigint,
                snap_id         bigint PRIMARY KEY,
                snap_ts	        timestamp,
                ins_acs_cnt     integer,
                ins_cpu_utl     integer
            ) PARTITION BY RANGE (snap_ts) interval ('1 month')
            (
                PARTITION P1 VALUES LESS THAN ('2025-06-01 00:00:00'),
                PARTITION P2 VALUES LESS THAN ('2025-07-01 00:00:00')
            );
            """
        try:
            cursor = self.connection.cursor()
            cursor.execute(query)
            cursor.close()

        except Exception as e:
            self.logger.warning("Create table 'snap_ins_info' failed: %s", e)

        # create snap_sql_info table
        query = """
            CREATE TABLE IF NOT EXISTS snap_sql_info (
                db_id           bigint,
                snap_id         bigint,
                snap_ts	        timestamp,
                unique_sql_id   bigint,
                sql_acs_cnt	    integer,
                sql_latency     integer,
                sql_cputime     integer,
                sql_qps	        integer
            ) PARTITION BY RANGE (snap_ts) interval ('1 month')
            (
                PARTITION P1 VALUES LESS THAN ('2025-06-01 00:00:00'),
                PARTITION P2 VALUES LESS THAN ('2025-07-01 00:00:00')
            );
            DO $$
            BEGIN
                IF NOT EXISTS (
                    SELECT 1 FROM pg_indexes 
                    WHERE schemaname = 'public' 
                    AND tablename = 'snap_sql_info' 
                    AND indexname = 'snap_sql_info_idx'
                ) THEN
                    CREATE INDEX snap_sql_info_idx ON snap_sql_info (snap_id);
                END IF;
            END $$;
            """
        try:
            cursor = self.connection.cursor()
            cursor.execute(query)
            cursor.close()

        except Exception as e:
            self.logger.warning("Create table 'snap_sql_info' failed: %s", e)

        # create snap_emergency_sql_info table
        # 首次触发应急预案的正常的sql快照，后续会持续和此快照进行对比
        query = """
            CREATE TABLE IF NOT EXISTS snap_emergency_sql_info (
                db_id           bigint,
                snap_id         bigint,
                snap_ts	        timestamp,
                unique_sql_id   bigint,
                sql_acs_cnt	    integer,
                sql_latency     integer,
                sql_cputime     integer,
                sql_qps	        integer,
                emergency_ts    timestamp,
                recovered       boolean
            ) PARTITION BY RANGE (snap_ts) interval ('1 month')
            (
                PARTITION P1 VALUES LESS THAN ('2025-06-01 00:00:00'),
                PARTITION P2 VALUES LESS THAN ('2025-07-01 00:00:00')
            );
            DO $$
            BEGIN
                IF NOT EXISTS (
                    SELECT 1 FROM pg_indexes 
                    WHERE schemaname = 'public' 
                    AND tablename = 'snap_emergency_sql_info' 
                    AND indexname = 'snap_emergency_sql_info_idx'
                ) THEN
                    CREATE INDEX snap_emergency_sql_info_idx ON snap_emergency_sql_info (snap_id);
                END IF;
            END $$;
            """
        try:
            cursor = self.connection.cursor()
            cursor.execute(query)
            cursor.close()

        except Exception as e:
            self.logger.warning("Create table 'snap_emergency_sql_info' failed: %s", e)

    def persist_sql_info(self, sql_info):
        """
        Persist SQL-level statistics
        """
        try:
            cursor = self.connection.cursor()
            cursor.execute("INSERT INTO snap_sql_info VALUES(%s, %s, %s, %s, %s, %s, %s, %s);",
                            (sql_info["db_id"], sql_info["snap_id"], sql_info["snap_ts"], sql_info["unique_sql_id"],
                            sql_info["sql_acs_cnt"], sql_info["sql_latency"], sql_info["sql_cputime"], sql_info["sql_qps"]))
            cursor.close()
            return

        except Exception as e:
            self.logger.error(f"Persist sql info failed: {e}")
            return

    def persist_emergency_sql_info(self, sql_info):
        """
        Persist SQL-level statistics (SQL that triggers emergency)
        """
        try:
            cursor = self.connection.cursor()
            cursor.execute("INSERT INTO snap_emergency_sql_info VALUES(%s, %s, %s, %s, %s, %s, %s, %s, %s, %s);",
                            (sql_info["db_id"], sql_info["snap_id"], sql_info["snap_ts"], sql_info["unique_sql_id"],
                            sql_info["sql_acs_cnt"], sql_info["sql_latency"], sql_info["sql_cputime"], sql_info["sql_qps"],
                            sql_info["emergency_ts"], sql_info["recovered"]))
            cursor.close()
            return

        except Exception as e:
            self.logger.error(f"Persist emergency sql info failed: {e}")
            return

    def persist_ins_info(self, ins_info):
        """
        Persist instance-level statistics
        """
        try:
            cursor = self.connection.cursor()
            cursor.execute("INSERT INTO snap_ins_info VALUES(%s, %s, %s, %s, %s);",
                            (ins_info["db_id"], ins_info["snap_id"], ins_info["snap_ts"],
                            ins_info["ins_acs_cnt"], ins_info["ins_cpu_utl"]))
            cursor.close()
            return

        except Exception as e:
            self.logger.error(f"Persist ins info failed: {e}")
            return

    def create_snap_id_sequence(self):
        """
        Create a sequence for generating snapshot IDs
        """
        try:
            cursor = self.connection.cursor()
            cursor.execute("CREATE SEQUENCE global_snap_id;")
            cursor.close()
            return

        except Exception as e:
            self.logger.warning(f"Create sequence failed: {e}")
            return

    def get_snap_id(self):
        """
        Get the latest snapshot ID
        """
        try:
            cursor = self.connection.cursor()
            cursor.execute("SELECT nextval('global_snap_id');")
            result = cursor.fetchall()
            cursor.close()
            return result

        except Exception as e:
            self.logger.error(f"Query sequence failed: {e}")
            return None

    def get_sql_info_snap(self, db_id, snap_id, unique_sql_id):
        """
        Query the last 10 snapshot records of a unique_sql_id
        """
        try:
            cursor = self.connection.cursor()
            cursor.execute("SELECT * FROM snap_sql_info WHERE db_id=%s AND snap_id BETWEEN %s AND %s AND unique_sql_id=%s ORDER BY snap_id DESC;",
                           (db_id, snap_id - 10, snap_id - 1, unique_sql_id))
            result = cursor.fetchall()
            cursor.close()
            return result

        except Exception as e:
            self.logger.error(f"Query sql info snapshot failed: {e}")
            return None

    def get_ins_info_snap(self, db_id, snap_id):
        try:
            cursor = self.connection.cursor()
            cursor.execute("SELECT * FROM snap_ins_info WHERE db_id=%s AND snap_id=%s;", (db_id, snap_id))
            result = cursor.fetchall()
            cursor.close()
            return result

        except Exception as e:
            self.logger.error(f"Query ins info snapshot failed: {e}")
            return None

    def get_emergency_sql_info_snap(self, db_id, unique_sql_id):
        """
        Query the un-recovered records of a unique_sql_id in the table that triggers the emergency
        """
        try:
            cursor = self.connection.cursor()
            cursor.execute("SELECT * FROM snap_emergency_sql_info WHERE db_id=%s AND unique_sql_id=%s AND recovered=FALSE;", (db_id, unique_sql_id))
            result = cursor.fetchall()
            cursor.close()
            return result

        except Exception as e:
            self.logger.error(f"Query emergency sql info snapshot failed: {e}")
            return None

    def get_emergency_sql_unrecovered(self, db_id):
        try:
            cursor = self.connection.cursor()
            cursor.execute("SELECT * FROM snap_emergency_sql_info WHERE db_id=%s AND recovered=FALSE;", (db_id, ))
            result = cursor.fetchall()
            cursor.close()
            return result

        except Exception as e:
            self.logger.error(f"Query unrecovered emergency sql failed: {e}")
            return None

    def update_emergency_sql_recovered(self, db_id, snap_id, unique_sql_id):
        try:
            cursor = self.connection.cursor()
            cursor.execute("UPDATE snap_emergency_sql_info SET recovered=TRUE WHERE db_id=%s AND snap_id=%s AND unique_sql_id=%s;", (db_id, snap_id, unique_sql_id))
            cursor.close()
            return

        except Exception as e:
            self.logger.error(f"Update emergency sql recovered failed: {e}")
            return