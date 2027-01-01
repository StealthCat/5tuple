-- The policy as it applies to events now, for the API. At most one row: none without a
-- policy, or if the newest revision is not unique. Hours that start at or before
-- cutoff_utc have expired, which is all of them while storage is off. This alone permits
-- nothing: see "The detail record" in the README.
CREATE OR REPLACE VIEW flowwatch.read_policy
DEFINER = flowwatch_view_owner SQL SECURITY DEFINER
AS SELECT active AS enabled, hours AS raw_hours,
    ifNull(toUnixTimestamp((SELECT events FROM flowwatch.cutoffs)), toUnixTimestamp('2100-01-01 00:00:00', 'UTC')) AS cutoff_utc, newest AS revision
FROM
(
    SELECT argMax(p.enabled, p.revision) AS active, argMax(p.raw_hours, p.revision) AS hours, max(p.revision) AS newest, count() AS policies,
        countIf(p.revision = (SELECT max(revision) FROM flowwatch.policy)) AS copies
    FROM flowwatch.policy AS p
)
WHERE policies > 0 AND copies = 1;

GRANT SELECT ON flowwatch.read_policy TO flowwatch_view_owner;
GRANT SELECT ON flowwatch.read_policy TO flowwatch_read_flows;

-- How many rows the tables hold, and nothing about them: enough to confirm a deletion,
-- and to refuse a start on top of old data.
GRANT SELECT(active, database, table, rows) ON system.parts TO flowwatch_policy;
