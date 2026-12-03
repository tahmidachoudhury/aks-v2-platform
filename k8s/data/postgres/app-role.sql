-- The app role the seven services connect as, owner of the orders database
-- so migrations can create tables, and the monitor role the OpenTelemetry
-- Collector reads metrics as. Safe to run any number of times.
--
-- Two callers: the image runs it once from /docker-entrypoint-initdb.d when
-- PGDATA is empty, and an operator runs it with kubectl exec to apply a
-- rotated password or repair a failed first init (k8s/data/README.md). The passwords are read
-- from the mounted Secret files, which follow the Secret, so they never
-- appear on a command line. The superuser gets the app role's value.
\set ON_ERROR_STOP on
\set app_password `cat /etc/postgres-credentials/password`
SELECT 'CREATE ROLE app LOGIN'
WHERE NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'app') \gexec
ALTER ROLE app WITH LOGIN PASSWORD :'app_password';
ALTER ROLE postgres WITH PASSWORD :'app_password';
ALTER DATABASE orders OWNER TO app;

-- monitor: pg_monitor and nothing else, so it reads the statistics views
-- and can't touch a table. Its own password, so the collector in platform
-- never holds the app or superuser one. Five connections at most: the
-- collector's postgresql receiver keeps three open, one to orders and two
-- to postgres, and needs a fourth during a scrape. The cap keeps the role
-- from taking the services' share of max_connections.
\set monitor_password `cat /etc/postgres-credentials/monitor-password`
SELECT 'CREATE ROLE monitor LOGIN'
WHERE NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'monitor') \gexec
ALTER ROLE monitor WITH LOGIN CONNECTION LIMIT 5 PASSWORD :'monitor_password';
GRANT pg_monitor TO monitor;
