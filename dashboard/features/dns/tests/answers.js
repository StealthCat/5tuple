// Written by features/dns/dns_test.go -update. Made-up data.
globalThis.ANSWERS = {
 "ambiguous": {
  "state": "ready",
  "from_utc": "2026-07-01T11:45:00Z",
  "to_utc": "2026-07-01T12:00:02Z",
  "truncated": false,
  "gap": false,
  "events": [
   {
    "time_utc": "2026-07-01T11:51:00Z",
    "server": "resolver-a",
    "name": "updates.example.test",
    "type": "A",
    "decision": "allowed",
    "reason": "not_listed",
    "answer": "expired"
   },
   {
    "time_utc": "2026-07-01T11:54:00Z",
    "server": "resolver-a",
    "name": "ads.example.test",
    "type": "A",
    "decision": "blocked",
    "reason": "blocklist_match",
    "answer": "none"
   },
   {
    "time_utc": "2026-07-01T11:57:00Z",
    "server": "resolver-a",
    "name": "media.example.test",
    "type": "AAAA",
    "decision": "allowed",
    "reason": "not_listed",
    "answer": "other"
   },
   {
    "time_utc": "2026-07-01T11:59:40Z",
    "server": "resolver-a",
    "name": "www.example.test",
    "type": "A",
    "decision": "allowed",
    "reason": "not_listed",
    "answer": "holds_address"
   },
   {
    "time_utc": "2026-07-01T11:59:50Z",
    "server": "resolver-a",
    "name": "cdn.example.test",
    "type": "A",
    "decision": "allowed",
    "reason": "not_listed",
    "answer": "holds_address"
   }
  ],
  "link": "ambiguous",
  "names": [
   "cdn.example.test",
   "www.example.test"
  ],
  "client": "one"
 },
 "blocked_only": {
  "state": "ready",
  "from_utc": "2026-07-01T11:45:00Z",
  "to_utc": "2026-07-01T12:00:02Z",
  "truncated": false,
  "gap": false,
  "events": [
   {
    "time_utc": "2026-07-01T11:59:00Z",
    "server": "resolver-a",
    "name": "ads.example.test",
    "type": "A",
    "decision": "blocked",
    "reason": "blocklist_match",
    "answer": "not_recorded"
   }
  ],
  "link": "blocked_only",
  "client": "one"
 },
 "client_unknown": {
  "state": "ready",
  "from_utc": "2026-07-01T11:45:00Z",
  "to_utc": "2026-07-01T12:00:02Z",
  "truncated": false,
  "gap": false,
  "events": [
   {
    "time_utc": "2026-07-01T11:51:00Z",
    "server": "resolver-a",
    "name": "updates.example.test",
    "type": "A",
    "decision": "allowed",
    "reason": "not_listed",
    "answer": "expired"
   },
   {
    "time_utc": "2026-07-01T11:54:00Z",
    "server": "resolver-a",
    "name": "ads.example.test",
    "type": "A",
    "decision": "blocked",
    "reason": "blocklist_match",
    "answer": "none"
   },
   {
    "time_utc": "2026-07-01T11:57:00Z",
    "server": "resolver-a",
    "name": "media.example.test",
    "type": "AAAA",
    "decision": "allowed",
    "reason": "not_listed",
    "answer": "other"
   },
   {
    "time_utc": "2026-07-01T11:59:40Z",
    "server": "resolver-a",
    "name": "www.example.test",
    "type": "A",
    "decision": "allowed",
    "reason": "not_listed",
    "answer": "holds_address"
   }
  ],
  "link": "client_unknown",
  "client": "unknown"
 },
 "consistent": {
  "state": "ready",
  "from_utc": "2026-07-01T11:45:00Z",
  "to_utc": "2026-07-01T12:00:02Z",
  "truncated": false,
  "gap": false,
  "events": [
   {
    "time_utc": "2026-07-01T11:51:00Z",
    "server": "resolver-a",
    "name": "updates.example.test",
    "type": "A",
    "decision": "allowed",
    "reason": "not_listed",
    "answer": "expired"
   },
   {
    "time_utc": "2026-07-01T11:54:00Z",
    "server": "resolver-a",
    "name": "ads.example.test",
    "type": "A",
    "decision": "blocked",
    "reason": "blocklist_match",
    "answer": "none"
   },
   {
    "time_utc": "2026-07-01T11:57:00Z",
    "server": "resolver-a",
    "name": "media.example.test",
    "type": "AAAA",
    "decision": "allowed",
    "reason": "not_listed",
    "answer": "other"
   },
   {
    "time_utc": "2026-07-01T11:59:40Z",
    "server": "resolver-a",
    "name": "www.example.test",
    "type": "A",
    "decision": "allowed",
    "reason": "not_listed",
    "answer": "holds_address"
   }
  ],
  "link": "consistent",
  "names": [
   "www.example.test"
  ],
  "client": "one"
 },
 "disabled": {
  "state": "disabled",
  "truncated": false,
  "gap": false,
  "events": []
 },
 "incomplete": {
  "state": "ready",
  "from_utc": "2026-07-01T11:45:00Z",
  "to_utc": "2026-07-01T12:00:02Z",
  "truncated": true,
  "gap": false,
  "events": [
   {
    "time_utc": "2026-07-01T11:51:00Z",
    "server": "resolver-a",
    "name": "updates.example.test",
    "type": "A",
    "decision": "allowed",
    "reason": "not_listed",
    "answer": "expired"
   },
   {
    "time_utc": "2026-07-01T11:54:00Z",
    "server": "resolver-a",
    "name": "ads.example.test",
    "type": "A",
    "decision": "blocked",
    "reason": "blocklist_match",
    "answer": "none"
   },
   {
    "time_utc": "2026-07-01T11:57:00Z",
    "server": "resolver-a",
    "name": "media.example.test",
    "type": "AAAA",
    "decision": "allowed",
    "reason": "not_listed",
    "answer": "other"
   },
   {
    "time_utc": "2026-07-01T11:59:40Z",
    "server": "resolver-a",
    "name": "www.example.test",
    "type": "A",
    "decision": "allowed",
    "reason": "not_listed",
    "answer": "holds_address"
   }
  ],
  "link": "incomplete",
  "client": "one"
 },
 "no_answers": {
  "state": "ready",
  "from_utc": "2026-07-01T11:45:00Z",
  "to_utc": "2026-07-01T12:00:02Z",
  "truncated": false,
  "gap": false,
  "events": [
   {
    "time_utc": "2026-07-01T11:51:00Z",
    "server": "resolver-a",
    "name": "updates.example.test",
    "type": "A",
    "decision": "allowed",
    "reason": "not_listed",
    "answer": "not_recorded"
   },
   {
    "time_utc": "2026-07-01T11:54:00Z",
    "server": "resolver-a",
    "name": "ads.example.test",
    "type": "A",
    "decision": "blocked",
    "reason": "blocklist_match",
    "answer": "not_recorded"
   },
   {
    "time_utc": "2026-07-01T11:59:40Z",
    "server": "resolver-a",
    "name": "www.example.test",
    "type": "A",
    "decision": "allowed",
    "reason": "not_listed",
    "answer": "not_recorded"
   }
  ],
  "link": "no_answers",
  "client": "one"
 },
 "no_source": {
  "state": "no_source",
  "truncated": false,
  "gap": false,
  "events": []
 },
 "none": {
  "state": "ready",
  "from_utc": "2026-07-01T11:45:00Z",
  "to_utc": "2026-07-01T12:00:02Z",
  "truncated": false,
  "gap": false,
  "events": [],
  "link": "none",
  "client": "one"
 },
 "reassigned": {
  "state": "ready",
  "from_utc": "2026-07-01T11:45:00Z",
  "to_utc": "2026-07-01T12:00:02Z",
  "truncated": false,
  "gap": false,
  "events": [
   {
    "time_utc": "2026-07-01T11:51:00Z",
    "server": "resolver-a",
    "name": "updates.example.test",
    "type": "A",
    "decision": "allowed",
    "reason": "not_listed",
    "answer": "expired"
   },
   {
    "time_utc": "2026-07-01T11:54:00Z",
    "server": "resolver-a",
    "name": "ads.example.test",
    "type": "A",
    "decision": "blocked",
    "reason": "blocklist_match",
    "answer": "none"
   },
   {
    "time_utc": "2026-07-01T11:57:00Z",
    "server": "resolver-a",
    "name": "media.example.test",
    "type": "AAAA",
    "decision": "allowed",
    "reason": "not_listed",
    "answer": "other"
   },
   {
    "time_utc": "2026-07-01T11:59:40Z",
    "server": "resolver-a",
    "name": "www.example.test",
    "type": "A",
    "decision": "allowed",
    "reason": "not_listed",
    "answer": "holds_address"
   }
  ],
  "link": "reassigned",
  "client": "changed"
 },
 "time_unknown": {
  "state": "ready",
  "truncated": false,
  "gap": false,
  "events": [],
  "link": "time_unknown"
 },
 "timeline": {
  "state": "ready",
  "from_utc": "2026-07-01T11:00:00Z",
  "to_utc": "2026-07-01T12:00:00Z",
  "truncated": false,
  "gap": false,
  "events": [
   {
    "time_utc": "2026-07-01T11:51:00Z",
    "server": "resolver-a",
    "name": "updates.example.test",
    "type": "A",
    "decision": "allowed",
    "reason": "not_listed",
    "answer": "not_recorded"
   },
   {
    "time_utc": "2026-07-01T11:54:00Z",
    "server": "resolver-a",
    "name": "ads.example.test",
    "type": "A",
    "decision": "blocked",
    "reason": "blocklist_match",
    "answer": "not_recorded"
   },
   {
    "time_utc": "2026-07-01T11:59:40Z",
    "server": "resolver-a",
    "name": "www.example.test",
    "type": "A",
    "decision": "allowed",
    "reason": "not_listed",
    "answer": "not_recorded"
   }
  ],
  "client": "unknown"
 },
 "timeline_cut": {
  "state": "ready",
  "from_utc": "2026-07-01T11:00:00Z",
  "to_utc": "2026-07-01T12:00:00Z",
  "truncated": true,
  "gap": true,
  "events": [
   {
    "time_utc": "2026-07-01T11:51:00Z",
    "server": "resolver-a",
    "name": "updates.example.test",
    "type": "A",
    "decision": "allowed",
    "reason": "not_listed",
    "answer": "not_recorded"
   },
   {
    "time_utc": "2026-07-01T11:54:00Z",
    "server": "resolver-a",
    "name": "ads.example.test",
    "type": "A",
    "decision": "blocked",
    "reason": "blocklist_match",
    "answer": "not_recorded"
   },
   {
    "time_utc": "2026-07-01T11:59:40Z",
    "server": "resolver-a",
    "name": "www.example.test",
    "type": "A",
    "decision": "allowed",
    "reason": "not_listed",
    "answer": "not_recorded"
   }
  ],
  "client": "unknown"
 },
 "timeline_empty": {
  "state": "ready",
  "from_utc": "2026-07-01T11:00:00Z",
  "to_utc": "2026-07-01T12:00:00Z",
  "truncated": false,
  "gap": false,
  "events": [],
  "client": "unknown"
 },
 "unavailable": {
  "state": "unavailable",
  "from_utc": "2026-07-01T11:45:00Z",
  "to_utc": "2026-07-01T12:00:02Z",
  "truncated": false,
  "gap": false,
  "events": []
 },
 "unmatched": {
  "state": "ready",
  "from_utc": "2026-07-01T11:45:00Z",
  "to_utc": "2026-07-01T12:00:02Z",
  "truncated": false,
  "gap": false,
  "events": [
   {
    "time_utc": "2026-07-01T11:51:00Z",
    "server": "resolver-a",
    "name": "updates.example.test",
    "type": "A",
    "decision": "allowed",
    "reason": "not_listed",
    "answer": "expired"
   },
   {
    "time_utc": "2026-07-01T11:54:00Z",
    "server": "resolver-a",
    "name": "ads.example.test",
    "type": "A",
    "decision": "blocked",
    "reason": "blocklist_match",
    "answer": "none"
   },
   {
    "time_utc": "2026-07-01T11:57:00Z",
    "server": "resolver-a",
    "name": "media.example.test",
    "type": "AAAA",
    "decision": "allowed",
    "reason": "not_listed",
    "answer": "other"
   }
  ],
  "link": "unmatched",
  "client": "one"
 }
};
