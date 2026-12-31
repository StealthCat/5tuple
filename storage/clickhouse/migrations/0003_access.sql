-- Views run as this account. Nobody can sign in with it.
CREATE USER IF NOT EXISTS flowwatch_view_owner IDENTIFIED WITH no_password HOST NONE;
GRANT SELECT ON flowwatch.events TO flowwatch_view_owner;
GRANT SELECT ON flowwatch.hourly TO flowwatch_view_owner;
GRANT SELECT ON flowwatch.daily TO flowwatch_view_owner;
GRANT SELECT ON flowwatch.policy TO flowwatch_view_owner;
GRANT SELECT ON flowwatch.expiry TO flowwatch_view_owner;

-- Reads are blocked at expiry or withdrawal, before the data is deleted.
CREATE OR REPLACE VIEW flowwatch.live_flows
DEFINER = flowwatch_view_owner SQL SECURITY DEFINER
AS SELECT * EXCEPT (content_hash, ingest_order, expires_at)
FROM flowwatch.events
WHERE (SELECT argMax(enabled, revision) FROM flowwatch.policy)
    AND observed_at >= (SELECT argMax(enabled_since, revision) FROM flowwatch.policy)
    AND hour IN (SELECT start FROM flowwatch.expiry WHERE tier = 'events' GROUP BY start HAVING min(expires_at) > now())
ORDER BY ingest_order
LIMIT 1 BY exporter_id, session_id, observation_domain, export_at, sequence, set_index, record_index;

CREATE OR REPLACE VIEW flowwatch.live_conflicts
DEFINER = flowwatch_view_owner SQL SECURITY DEFINER
AS SELECT exporter_id, session_id, observation_domain, export_at, sequence, set_index, record_index,
    uniqExact(content_hash) AS versions
FROM flowwatch.events
WHERE (SELECT argMax(enabled, revision) FROM flowwatch.policy)
    AND hour IN (SELECT start FROM flowwatch.expiry WHERE tier = 'events' GROUP BY start HAVING min(expires_at) > now())
GROUP BY exporter_id, session_id, observation_domain, export_at, sequence, set_index, record_index
HAVING versions > 1;

CREATE OR REPLACE VIEW flowwatch.live_hourly
DEFINER = flowwatch_view_owner SQL SECURITY DEFINER
AS SELECT hour, exporter_id, direction, sampling, flows, flows_with_bytes, flows_with_packets, bytes, packets
FROM flowwatch.hourly FINAL
WHERE (SELECT argMax(enabled, revision) FROM flowwatch.policy)
    AND day IN (SELECT start FROM flowwatch.expiry WHERE tier = 'hourly' GROUP BY start HAVING min(expires_at) > now());

CREATE OR REPLACE VIEW flowwatch.live_daily
DEFINER = flowwatch_view_owner SQL SECURITY DEFINER
AS SELECT day, exporter_id, direction, sampling, flows, flows_with_bytes, flows_with_packets, bytes, packets
FROM flowwatch.daily FINAL
WHERE (SELECT argMax(enabled, revision) FROM flowwatch.policy)
    AND day IN (SELECT start FROM flowwatch.expiry WHERE tier = 'daily' GROUP BY start HAVING min(expires_at) > now());

-- The writer cannot read, change or delete events.
CREATE ROLE IF NOT EXISTS flowwatch_writer;
GRANT INSERT ON flowwatch.events TO flowwatch_writer;
GRANT SELECT ON flowwatch.policy TO flowwatch_writer;
GRANT SELECT ON flowwatch.maintenance TO flowwatch_writer;

CREATE ROLE IF NOT EXISTS flowwatch_maintenance;
GRANT SELECT, ALTER DELETE, TRUNCATE ON flowwatch.events TO flowwatch_maintenance;
GRANT SELECT, INSERT, ALTER DELETE, TRUNCATE ON flowwatch.hourly TO flowwatch_maintenance;
GRANT SELECT, INSERT, ALTER DELETE, TRUNCATE ON flowwatch.daily TO flowwatch_maintenance;
GRANT SELECT, INSERT, TRUNCATE ON flowwatch.expiry TO flowwatch_maintenance;
GRANT SELECT ON flowwatch.policy TO flowwatch_maintenance;
GRANT SELECT, INSERT ON flowwatch.maintenance TO flowwatch_maintenance;
GRANT SELECT ON system.parts TO flowwatch_maintenance;

CREATE ROLE IF NOT EXISTS flowwatch_policy;
GRANT SELECT, INSERT ON flowwatch.policy TO flowwatch_policy;
GRANT TRUNCATE ON flowwatch.events TO flowwatch_policy;
GRANT TRUNCATE ON flowwatch.hourly TO flowwatch_policy;
GRANT TRUNCATE ON flowwatch.daily TO flowwatch_policy;
GRANT TRUNCATE ON flowwatch.expiry TO flowwatch_policy;

-- For the API: viewers get totals, administrators also get flows.
CREATE ROLE IF NOT EXISTS flowwatch_read_totals;
GRANT SELECT ON flowwatch.live_hourly TO flowwatch_read_totals;
GRANT SELECT ON flowwatch.live_daily TO flowwatch_read_totals;

CREATE ROLE IF NOT EXISTS flowwatch_read_flows;
GRANT SELECT ON flowwatch.live_flows TO flowwatch_read_flows;
GRANT SELECT ON flowwatch.live_conflicts TO flowwatch_read_flows;
