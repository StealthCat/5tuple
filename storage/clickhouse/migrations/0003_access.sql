-- Views run as this account. Nobody can sign in with it.
CREATE USER IF NOT EXISTS flowwatch_view_owner IDENTIFIED WITH no_password HOST NONE;
GRANT SELECT ON flowwatch.events TO flowwatch_view_owner;
GRANT SELECT ON flowwatch.hourly TO flowwatch_view_owner;
GRANT SELECT ON flowwatch.daily TO flowwatch_view_owner;
GRANT SELECT ON flowwatch.policy TO flowwatch_view_owner;
GRANT SELECT ON flowwatch.closed TO flowwatch_view_owner;
GRANT SELECT ON flowwatch.cutoffs TO flowwatch_view_owner;
GRANT SELECT ON flowwatch.gateways TO flowwatch_view_owner;
GRANT SELECT ON flowwatch.live_flows TO flowwatch_view_owner;

-- Hours and days that start at or before these times have expired. Each limit applies
-- to everything that started before the limit was replaced, and the shortest one wins.
-- A shorter limit therefore works at once, and a longer one brings nothing back.
-- policy.deadline in services/writer is the same rule. Everything is expired while
-- storage is off.
CREATE OR REPLACE VIEW flowwatch.cutoffs
DEFINER = flowwatch_view_owner SQL SECURITY DEFINER
AS WITH (SELECT argMax(enabled, revision) FROM flowwatch.policy) AS active, toDateTime('2100-01-01 00:00:00', 'UTC') AS never
SELECT
    if(active, max(least(now('UTC') - toIntervalHour(raw_hours), until)), never) AS events,
    if(active, max(least(now('UTC') - toIntervalDay(hourly_days), until)), never) AS hourly,
    if(active, max(least(now('UTC') - toIntervalDay(daily_days + 1), until)), never) AS daily
FROM
(
    SELECT *, leadInFrame(toDateTime(changed_at, 'UTC'), 1, toDateTime('2100-01-01 00:00:00', 'UTC'))
        OVER (ORDER BY revision ROWS BETWEEN UNBOUNDED PRECEDING AND UNBOUNDED FOLLOWING) AS until
    FROM flowwatch.policy
)
WHERE revision > (SELECT maxIf(revision, NOT enabled) FROM flowwatch.policy);

-- Reads are blocked at expiry or withdrawal, before the data is deleted.
CREATE OR REPLACE VIEW flowwatch.live_flows
DEFINER = flowwatch_view_owner SQL SECURITY DEFINER
AS SELECT * EXCEPT (content_hash, ingest_order, expires_at)
FROM
(
    -- Pick the first delivery before hiding expired hours. The other way round, a
    -- conflicting later delivery would take the place of a hidden first one.
    SELECT * FROM flowwatch.events
    WHERE observed_at >= (SELECT argMax(enabled_since, revision) FROM flowwatch.policy)
    ORDER BY ingest_order
    LIMIT 1 BY exporter_id, session_id, observation_domain, export_at, sequence, set_index, record_index
)
WHERE hour > (SELECT events FROM flowwatch.cutoffs) AND hour NOT IN (SELECT hour FROM flowwatch.closed WHERE deleted);

-- Totals of all other exporters. They may describe one person's device, so they are
-- calculated from the events on every read, never stored, and go when the events go.
CREATE OR REPLACE VIEW flowwatch.live_unverified_hourly
DEFINER = flowwatch_view_owner SQL SECURITY DEFINER
AS SELECT hour, exporter_id, direction, sampling, count() AS flows, count(bytes_delta) AS flows_with_bytes,
    count(packets_delta) AS flows_with_packets, sum(toUInt128(ifNull(bytes_delta, 0))) AS bytes, sum(toUInt128(ifNull(packets_delta, 0))) AS packets
FROM flowwatch.live_flows
WHERE exporter_id NOT IN (SELECT exporter_id FROM flowwatch.gateways GROUP BY exporter_id HAVING argMax(verified, revision))
GROUP BY hour, exporter_id, direction, sampling;

CREATE OR REPLACE VIEW flowwatch.live_conflicts
DEFINER = flowwatch_view_owner SQL SECURITY DEFINER
AS SELECT exporter_id, session_id, observation_domain, export_at, sequence, set_index, record_index,
    uniqExact(content_hash) AS versions
FROM flowwatch.events
WHERE hour > (SELECT events FROM flowwatch.cutoffs) AND hour NOT IN (SELECT hour FROM flowwatch.closed WHERE deleted)
GROUP BY exporter_id, session_id, observation_domain, export_at, sequence, set_index, record_index
HAVING versions > 1;

CREATE OR REPLACE VIEW flowwatch.live_hourly
DEFINER = flowwatch_view_owner SQL SECURITY DEFINER
AS SELECT hour, exporter_id, direction, sampling, flows, flows_with_bytes, flows_with_packets, bytes, packets
FROM flowwatch.hourly FINAL
WHERE day > (SELECT hourly FROM flowwatch.cutoffs)
    AND exporter_id IN (SELECT exporter_id FROM flowwatch.gateways GROUP BY exporter_id HAVING argMax(verified, revision));

CREATE OR REPLACE VIEW flowwatch.live_daily
DEFINER = flowwatch_view_owner SQL SECURITY DEFINER
AS SELECT day, exporter_id, direction, sampling, flows, flows_with_bytes, flows_with_packets, bytes, packets
FROM flowwatch.daily FINAL
WHERE day > (SELECT daily FROM flowwatch.cutoffs)
    AND exporter_id IN (SELECT exporter_id FROM flowwatch.gateways GROUP BY exporter_id HAVING argMax(verified, revision));

-- The writer cannot read, change or delete events.
CREATE ROLE IF NOT EXISTS flowwatch_writer;
GRANT INSERT ON flowwatch.events TO flowwatch_writer;
GRANT SELECT ON flowwatch.policy TO flowwatch_writer;
GRANT SELECT ON flowwatch.maintenance TO flowwatch_writer;
GRANT SELECT ON flowwatch.closed TO flowwatch_writer;

CREATE ROLE IF NOT EXISTS flowwatch_maintenance;
GRANT SELECT, ALTER DELETE, TRUNCATE ON flowwatch.events TO flowwatch_maintenance;
GRANT SELECT, INSERT, ALTER DELETE, TRUNCATE ON flowwatch.hourly TO flowwatch_maintenance;
GRANT SELECT, INSERT, ALTER DELETE, TRUNCATE ON flowwatch.daily TO flowwatch_maintenance;
GRANT SELECT, INSERT, TRUNCATE ON flowwatch.closed TO flowwatch_maintenance;
GRANT SELECT ON flowwatch.policy TO flowwatch_maintenance;
GRANT SELECT ON flowwatch.gateways TO flowwatch_maintenance;
GRANT SELECT, INSERT ON flowwatch.maintenance TO flowwatch_maintenance;
GRANT SELECT ON system.parts TO flowwatch_maintenance;

CREATE ROLE IF NOT EXISTS flowwatch_policy;
GRANT SELECT, INSERT ON flowwatch.policy TO flowwatch_policy;
GRANT TRUNCATE ON flowwatch.events TO flowwatch_policy;
GRANT TRUNCATE ON flowwatch.hourly TO flowwatch_policy;
GRANT TRUNCATE ON flowwatch.daily TO flowwatch_policy;
GRANT TRUNCATE ON flowwatch.closed TO flowwatch_policy;
GRANT SELECT, INSERT ON flowwatch.gateways TO flowwatch_policy;

-- For the API: viewers get totals of verified gateways. Anything that may lead to a
-- device is for administrators.
CREATE ROLE IF NOT EXISTS flowwatch_read_totals;
GRANT SELECT ON flowwatch.live_hourly TO flowwatch_read_totals;
GRANT SELECT ON flowwatch.live_daily TO flowwatch_read_totals;

CREATE ROLE IF NOT EXISTS flowwatch_read_flows;
GRANT SELECT ON flowwatch.live_flows TO flowwatch_read_flows;
GRANT SELECT ON flowwatch.live_conflicts TO flowwatch_read_flows;
GRANT SELECT ON flowwatch.live_unverified_hourly TO flowwatch_read_flows;
