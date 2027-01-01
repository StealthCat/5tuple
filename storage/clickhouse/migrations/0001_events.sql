-- Raw flow v1 events. Restricted activity data: at most 24 hours.
--
-- Events pass through three tables. Writers insert into "incoming". Maintenance moves
-- them to "checking", and copies to "events" only the first delivery of each replay
-- key. A conflicting delivery never gets into "events", so it cannot take the place of
-- the first one when that expires, however it is deleted. Only "events" can be read.
--
-- All rows of an hour share one partition and one expiry, so an hour is always
-- deleted whole.
CREATE TABLE IF NOT EXISTS flowwatch.incoming
(
    exporter_id UUID,
    session_id UUID,
    observation_domain UInt32,
    export_at DateTime('UTC'),
    sequence UInt32,
    set_index UInt16,
    record_index UInt16,
    template_id UInt16,
    template_revision UInt32,
    received_at DateTime64(9, 'UTC'),

    observed_at DateTime64(3, 'UTC') COMMENT 'Flow end, else flow start, else export time',
    observed_from Enum8('end' = 1, 'start' = 2, 'export' = 3),
    hour DateTime('UTC'),

    start_utc Nullable(DateTime64(3, 'UTC')),
    end_utc Nullable(DateTime64(3, 'UTC')),
    family Nullable(UInt8),
    src_addr Nullable(IPv6) COMMENT 'IPv4 is stored as ::ffff:a.b.c.d. Use family to tell them apart',
    dst_addr Nullable(IPv6),
    src_port Nullable(UInt16),
    dst_port Nullable(UInt16),
    protocol Nullable(UInt8),
    ingress_interface Nullable(UInt32),
    egress_interface Nullable(UInt32),
    ingress_vlan Nullable(UInt16),
    egress_vlan Nullable(UInt16),
    bytes_delta Nullable(UInt64),
    packets_delta Nullable(UInt64),
    bytes_total Nullable(UInt64),
    packets_total Nullable(UInt64),
    direction Enum8('absent' = 0, 'ingress' = 1, 'egress' = 2, 'unknown' = 3, 'unsupported' = 4),
    nat_evidence Enum8('absent' = 0, 'post_translation_fields' = 1, 'unknown' = 3, 'unsupported' = 4),
    sampling Enum8('absent' = 0, 'record' = 1, 'options' = 2, 'unknown' = 3, 'unsupported' = 4),
    sampling_legacy_interval Nullable(UInt32),
    sampling_legacy_algorithm Nullable(UInt8),
    sampling_selector_algorithm Nullable(UInt16),
    sampling_packet_interval Nullable(UInt32),
    sampling_packet_space Nullable(UInt32),
    unknown_fields Array(LowCardinality(String)) COMMENT 'A NULL field listed in neither array was absent',
    unsupported_fields Array(LowCardinality(String)),

    content_hash UInt64 COMMENT 'Normalized content without receipt time',
    ingest_order UInt64 COMMENT 'Increases with every event a writer accepts',
    keep_first UInt64 MATERIALIZED 18446744073709551615 - ingest_order,
    expires_at DateTime('UTC'),

    CONSTRAINT hour_matches CHECK hour = toStartOfHour(observed_at),
    CONSTRAINT lifetime CHECK expires_at > hour AND expires_at <= hour + INTERVAL 24 HOUR
)
ENGINE = ReplacingMergeTree(keep_first)
PARTITION BY toUnixTimestamp(hour)
ORDER BY (exporter_id, session_id, observation_domain, export_at, sequence, set_index, record_index, content_hash)
TTL expires_at DELETE
SETTINGS ttl_only_drop_parts = 1, merge_with_ttl_timeout = 600, old_parts_lifetime = 60,
    min_free_disk_ratio_to_perform_insert = 0.1;

-- Append-only. The newest row is the policy. No row means storage is off. Older rows
-- still count: see flowwatch.cutoffs.
CREATE TABLE IF NOT EXISTS flowwatch.policy
(
    revision UInt64,
    enabled Bool,
    enabled_since DateTime64(3, 'UTC') COMMENT 'Older observations are refused',
    changed_at DateTime64(3, 'UTC'),
    raw_hours UInt8,
    hourly_days UInt8,
    daily_days UInt8,
    CONSTRAINT ceilings CHECK NOT enabled OR (raw_hours BETWEEN 2 AND 24 AND hourly_days BETWEEN 3 AND 30 AND daily_days BETWEEN 3 AND 30)
)
ENGINE = MergeTree
ORDER BY revision;

CREATE TABLE IF NOT EXISTS flowwatch.checking AS flowwatch.incoming;

CREATE TABLE IF NOT EXISTS flowwatch.events AS flowwatch.incoming;

-- On a full disk, new events are refused first. What is already here can be finished.
ALTER TABLE flowwatch.events MODIFY SETTING min_free_disk_ratio_to_perform_insert = 0;

-- Deliveries that share a replay key with an event but differ in content. A row
-- expires with the earlier of the two.
CREATE TABLE IF NOT EXISTS flowwatch.conflicts
(
    exporter_id UUID,
    session_id UUID,
    observation_domain UInt32,
    export_at DateTime('UTC'),
    sequence UInt32,
    set_index UInt16,
    record_index UInt16,
    content_hash UInt64,
    hour DateTime('UTC'),
    expires_at DateTime('UTC')
)
ENGINE = ReplacingMergeTree
PARTITION BY toUnixTimestamp(hour)
ORDER BY (exporter_id, session_id, observation_domain, export_at, sequence, set_index, record_index, content_hash)
TTL expires_at DELETE
SETTINGS ttl_only_drop_parts = 1, merge_with_ttl_timeout = 600, old_parts_lifetime = 60;

-- The latest export time per observation hour, recorded before the events are. Once an
-- hour has expired, nothing can show whether an event exported by then repeats one of
-- it, so maintenance refuses such events. Holds times only.
CREATE TABLE IF NOT EXISTS flowwatch.hours
(
    hour DateTime('UTC'),
    exported_until SimpleAggregateFunction(max, DateTime('UTC'))
)
ENGINE = AggregatingMergeTree
ORDER BY hour
TTL hour + INTERVAL 40 DAY DELETE;

-- One row per completed maintenance run. The writer stops when these stop.
CREATE TABLE IF NOT EXISTS flowwatch.maintenance
(
    completed_at DateTime64(3, 'UTC')
)
ENGINE = MergeTree
ORDER BY completed_at
TTL toDateTime(completed_at) + INTERVAL 7 DAY DELETE;
