EMER_CURSOR_Y_START = 44 # start pos_y of emergency module
EMER_CURSOR_X_START = 0

MEM_CURSOR_Y_START = 10 # start pos_y of memory monitor
MEM_CURSOR_X_START = 0

DETAIL_HELP = ("Combined argument example:\n"
               "-u [USER] -p [PORT] -i [INTERVAL] e.g. gstop -u dbadmin -p 12345 -i 5: Connect with user dbadmin and port 12345 and refresh every 5 secs\n"
               "-u [USER] -p [PORT] -i [INTERVAL] -l [LOG_INTERVAL] e.g. gstop -u dbadmin -p 12345 -i 5 -l 1: Connect as above, and refresh every 1 secs with log\n"
               "\n"
               "\n"
               "Hot Keys:\n"
               "   Cmd	Description\n"
               "   r	以实时方式展示事件监控数据\n"
               "   c	以累计方式展示事件监控数据\n"
               "   s	进入会话选择状态，需配合下面短命令使用\n"
               "        方向键: 通过键盘方向键逐行移动选择会话\n"
               "        n: 向下翻页\n"
               "        N: 向上翻页\n"
               "        t: 以会话执行的SQL语句耗时进行排序展示会话数据\n"
               "        m: 以会话的内存占用进行排序展示会话数据\n"
               "        e: 以会话的等待事件进行排序展示会话数据\n"
               "        k: 一键终结当前选择的会话\n"
               "        K: 一键终结和当前会话SQL ID相同的所有会话\n"
               "        p: 展示会话详细信息以及各类会话查杀（SQL ID、SQL文本、客户端信息、执行计划、阻塞树等）\n"
               "   e	进入应急预案选择状态，需配合下面短命令使用\n"
               "        方向键: 通过键盘方向键逐行移动选择内容\n"
               "        详细的短命令清单见下表，不同的应急场景都有独立的短命令\n"
               "   q	退出工具\n"
               "\n"
               "\n"
               "Emergency Hot Keys:\n"
               "   应急预案场景  Cmd  Description\n"
               "   执行计划跳变  k    分批查杀发生执行计划跳变的会话\n"
               "\n"
               "\n"
               "DESCRIPTION FOR EACH MONITOR\n"
               "PART I -- DB Monitor\n"
               "   * 数据库版本: 形似503.1.0.SPCXXX GaussDB\n"
               "   * 当前工具登录数据库的用户名\n"
               "   * 当前时间: 格式为yyyy-mm-dd hh:mm:ss\n"
               "   * 数据库进程运行时长(d): 格式为d-hh:mm:ss\n"
               "   * PRI: 数据库集群主节点\n"
               "   * dyn: 动态内存总用量，数据库内各会话使用的动态内存总和\n"
               "   * pcache: 计划缓存总用量，数据库内各会话使用的计划缓存总和\n"
               "   * db%: 数据库繁忙度，数据库使用的CPU时间除以操作系统CPU时间的占比\n"
               "   * WTR%: 等待时间占比，数据库内非CPU时间除以数据库内DB时间的占比\n"
               "PART II -- OS Monitor\n"
               "   * LOAD: 当前节点上操作系统最近一分钟负载\n"
               "   * %CPU: 当前节点上操作系统CPU使用率\n"
               "   * %MEM: 当前节点内存使用率\n"
               "   * r/s: 每秒IO读取次数\n"
               "   * w/s: 每秒IO写入次数\n"
               "   * rkB/s: 每秒IO读取大小（单位：kB）\n"
               "   * wkB/s: 每秒IO写入大小（单位：kB）\n"
               "   * r_await: 平均每次读请求等待时间（单位：毫秒）\n"
               "   * w_await: 平均每次写请求等待时间（单位：毫秒）\n"
               "   * r_asize(kB): 平均每次读IO大小（单位：kB）\n"
               "   * w_asize(kB): 平均每次写IO大小（单位：kB）\n"
               "   * aqu-sz: 磁盘请求队列的平均长度\n"
               "PART III -- INSTANCE Monitor\n"
               "   * SN: 当前连接数据库的会话数\n"
               "   * AN: 当前非空闲等待的会话数\n"
               "   * ASC: 正在执行SQL的活跃会话数\n"
               "   * ASI: 正在等待IO的活跃会话数\n"
               "   * IDL: 处于空闲等待的会话数\n"
               "   * MBPS: 数据库进程的IO读写量\n"
               "   * TPS: 数据库当前TPS\n"
               "   * QPS: 数据库当前QPS，该统计项不包含用户执行的SET语句以及执行的存储过程\n"
               "   * P80: 数据库最近10秒SQL的P80时延\n"
               "   * P95: 数据库最近10秒SQL的P95时延\n"
               "   * XLOG(kB/s): XLOG生成速率\n"
               "   * CONNECTION(c/m): 连接数使用率，括号中的C表示当前连接数，M表示最大连接数\n"
               "   * THREADPOOL: 线程池使用率\n"
               "PART IV -- EVENT Monitor\n"
               "   * EVENT(RT/C): 等待事件的名称，RT表示实时数据，C表示累积数据\n"
               "   * TOTAL WAITS: 等待事件在统计周期内出现的次数\n"
               "   * TIME(us): 等待事件在统计周期内的耗时（单位：微秒）\n"
               "   * AVG(us): 等待事件的平均单次耗时（单位：微秒）\n"
               "   * PCT: 等待事件的耗时占总耗时的比例\n"
               "   * WAIT_CLASS: 等待事件所属的类别\n"
               "PART V -- SESSION Monitor\n"
               "   * SPID: 后台线程ID\n"
               "   * USR: 登录该后台的用户名\n"
               "   * PROG: 连接到该后台的应用名（application name），用于区分不同的作业程序\n"
               "   * PGA(m): 后台线程的动态内存使用量\n"
               "   * SQLID: SQL语句对应的unique sql id\n"
               "   * SQL: SQL语句文本\n"
               "   * OPN: SQL语句对应的操作类型\n"
               "   * BLOCKER: 阻塞当前会话的后台线程ID，如果没有则为None\n"
               "   * E/T(ms): 当前SQL语句的耗时（单位：毫秒）\n"
               "   * STA: 当前会话状态\n"
               "   * STE: 后台线程状态（'ON CPU' 'USR I / O' 'WAITING'）\n"
               "   * EVENT: 后台线程上报的等待事件\n"
               "   * SParse: SQL语句的软解析率\n"
               "   * BLK: 会话的阻塞状态（\"H\"表示锁占有者 \"W\"表示锁等待者 \"H&W\"表示两者都是）"
            )

TERMINATE_LIMITED_SESSIONS_ANONYMOUS_BLOCK = """
                DO $$
                DECLARE
                    target_unique_sql_id bigint := {unique_sql_id};
                    max_terminate_count integer := {max_terminate_count};
                    v_record record;
                    v_count integer := 0;
                BEGIN
                    RAISE NOTICE 'start terminate sessions with unique_sql_id = %', target_unique_sql_id;

                    FOR v_record IN 
                        SELECT pid 
                        FROM pg_stat_activity 
                        WHERE unique_sql_id = target_unique_sql_id
                    LOOP
                        BEGIN
                            PERFORM pg_terminate_backend(v_record.pid);
                            RAISE NOTICE 'terminate PID: %', v_record.pid;
                            v_count := v_count + 1;
                        EXCEPTION
                            WHEN OTHERS THEN
                                RAISE NOTICE 'terminate PID: % failed, error: %', v_record.pid, SQLERRM;
                        END;

                        IF v_count >= max_terminate_count THEN
                            RAISE NOTICE 'terminate finished, % sessions in total', v_count;
                            EXIT;
                        END IF;
                    END LOOP;

                    RAISE NOTICE 'terminate finished, % sessions in total', v_count;
                END $$;
                """

TERMINATE_LIMITED_SESSIONS_WITHTIME_ANONYMOUS_BLOCK = """
                DO $$
                DECLARE
                    target_unique_sql_id bigint := {unique_sql_id};
                    max_terminate_count integer := {max_terminate_count};
                    min_execution_time interval := '{timeout_thresh} ms'::interval;
                    v_record record;
                    v_count integer := 0;
                BEGIN
                    RAISE NOTICE 'start terminate sessions with unique_sql_id = %', target_unique_sql_id;

                    FOR v_record IN 
                        SELECT pid, xact_start, state
                        FROM pg_stat_activity 
                        WHERE unique_sql_id = target_unique_sql_id
                            AND state = 'active'
                            AND xact_start IS NOT NULL
                            AND (clock_timestamp() - xact_start) > min_execution_time
                        ORDER BY xact_start ASC
                    LOOP
                        BEGIN
                            PERFORM pg_terminate_backend(v_record.pid);
                            RAISE NOTICE 'terminate PID: %', v_record.pid;
                            v_count := v_count + 1;
                        EXCEPTION
                            WHEN OTHERS THEN
                                RAISE NOTICE 'terminate PID: % failed, error: %', v_record.pid, SQLERRM;
                        END;

                        IF v_count >= max_terminate_count THEN
                            RAISE NOTICE 'terminate finished, % sessions in total', v_count;
                            EXIT;
                        END IF;
                    END LOOP;

                    RAISE NOTICE 'terminate finished, % sessions in total', v_count;
                END $$;
                """

TERMINATE_UNLIMITED_SESSIONS_ANONYMOUS_BLOCK = """
                DO $$
                DECLARE
                    target_unique_sql_id bigint := {unique_sql_id};
                    v_record record;
                    v_count integer := 0;
                BEGIN
                    RAISE NOTICE 'start terminate sessions with unique_sql_id = %', target_unique_sql_id;

                    FOR v_record IN 
                        SELECT pid 
                        FROM pg_stat_activity 
                        WHERE unique_sql_id = target_unique_sql_id
                    LOOP
                        BEGIN
                            PERFORM pg_terminate_backend(v_record.pid);
                            RAISE NOTICE 'terminate PID: %', v_record.pid;
                            v_count := v_count + 1;
                        EXCEPTION
                            WHEN OTHERS THEN
                                RAISE NOTICE 'terminate PID: % failed, error: %', v_record.pid, SQLERRM;
                        END;
                    END LOOP;

                    RAISE NOTICE 'terminate finished, % sessions in total', v_count;
                END $$;
                """

TERMINATE_UNLIMITED_SESSIONS_WITHTIME_ANONYMOUS_BLOCK = """
                DO $$
                DECLARE
                    target_unique_sql_id bigint := {unique_sql_id};
                    min_execution_time interval := '{timeout_thresh} ms'::interval;
                    v_record record;
                    v_count integer := 0;
                BEGIN
                    RAISE NOTICE 'start terminate sessions with unique_sql_id = %', target_unique_sql_id;

                    FOR v_record IN 
                        SELECT pid, xact_start, state
                        FROM pg_stat_activity 
                        WHERE unique_sql_id = target_unique_sql_id
                            AND state = 'active'
                            AND xact_start IS NOT NULL
                            AND (clock_timestamp() - xact_start) > min_execution_time
                        ORDER BY xact_start ASC
                    LOOP
                        BEGIN
                            PERFORM pg_terminate_backend(v_record.pid);
                            RAISE NOTICE 'terminate PID: %', v_record.pid;
                            v_count := v_count + 1;
                        EXCEPTION
                            WHEN OTHERS THEN
                                RAISE NOTICE 'terminate PID: % failed, error: %', v_record.pid, SQLERRM;
                        END;
                    END LOOP;

                    RAISE NOTICE 'terminate finished, % sessions in total', v_count;
                END $$;
                """