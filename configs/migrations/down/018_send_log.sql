-- Down for 018_send_log. NOT run by the migrator (it only reads
-- migrations/*.sql); apply by hand, then delete the schema_migrations row of
-- 018_send_log. Loses two weeks of send counts, nothing else. Rolling back only
-- the code does not need this.

DROP TABLE IF EXISTS email.send_log;
