-- Append-only, set by an operator. The newest row per exporter counts. An exporter
-- without a row may be one person's device, so it never gets the totals below.
CREATE TABLE IF NOT EXISTS flowwatch.gateways
(
    revision UInt64,
    exporter_id UUID,
    verified Bool COMMENT 'Confirmed to be a shared gateway, not a device of one person'
)
ENGINE = MergeTree
ORDER BY (exporter_id, revision);

-- Totals of verified gateways, without addresses, ports, VLANs, interfaces or sessions.
-- Maintenance recalculates whole buckets, and the highest version wins. There is
-- no materialized view on purpose: it would count a repeated insert twice.
--
-- Totals are as observed, never scaled by sampling. Ingress and egress may describe
-- the same traffic, so do not add them together.
CREATE TABLE IF NOT EXISTS flowwatch.hourly
(
    day DateTime('UTC'),
    hour DateTime('UTC'),
    exporter_id UUID,
    direction Enum8('absent' = 0, 'ingress' = 1, 'egress' = 2, 'unknown' = 3, 'unsupported' = 4),
    sampling Enum8('absent' = 0, 'record' = 1, 'options' = 2, 'unknown' = 3, 'unsupported' = 4),
    flows UInt64,
    flows_with_bytes UInt64 COMMENT 'Flows with an observed bytes_delta, including zero',
    flows_with_packets UInt64,
    bytes UInt128,
    packets UInt128,
    version UInt64,
    expires_at DateTime('UTC'),
    CONSTRAINT lifetime CHECK expires_at > day AND expires_at <= day + INTERVAL 30 DAY
)
ENGINE = ReplacingMergeTree(version)
PARTITION BY toUnixTimestamp(day)
ORDER BY (hour, exporter_id, direction, sampling)
TTL expires_at DELETE
SETTINGS ttl_only_drop_parts = 1, merge_with_ttl_timeout = 600, old_parts_lifetime = 60;

CREATE TABLE IF NOT EXISTS flowwatch.daily
(
    day DateTime('UTC'),
    exporter_id UUID,
    direction Enum8('absent' = 0, 'ingress' = 1, 'egress' = 2, 'unknown' = 3, 'unsupported' = 4),
    sampling Enum8('absent' = 0, 'record' = 1, 'options' = 2, 'unknown' = 3, 'unsupported' = 4),
    flows UInt64,
    flows_with_bytes UInt64,
    flows_with_packets UInt64,
    bytes UInt128,
    packets UInt128,
    version UInt64,
    expires_at DateTime('UTC'),
    CONSTRAINT lifetime CHECK expires_at > day AND expires_at <= day + INTERVAL 31 DAY
)
ENGINE = ReplacingMergeTree(version)
PARTITION BY toUnixTimestamp(day)
ORDER BY (day, exporter_id, direction, sampling)
TTL expires_at DELETE
SETTINGS ttl_only_drop_parts = 1, merge_with_ttl_timeout = 600, old_parts_lifetime = 60;
