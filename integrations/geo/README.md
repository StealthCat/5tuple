# Offline registration indexes

A trusted local process can pass UTF-8 JSON strings to `require('./local').fromJSON({country, asn})`. Omit either input when unavailable. Never serve this directory, a provider file or lookup results to a browser. Use only locally licensed data permitting the intended use and derived display. Record its license and verify terms, attribution, provenance and expiry before conversion. A metadata field cannot establish permission. No vendor database, download, DNS service, file path handler or updater is included.

Each independent input is an object with the following fields.

| Field | Meaning |
| --- | --- |
| kind | `country` or `asn` |
| version, license | Nonempty labels up to 100 characters. Version is displayable, license stays local. |
| issued, expires | UTC dates in YYYY-MM-DD form. Inclusive start and exclusive end. |
| entries | Up to 100,000 unique aligned IPv4 or IPv6 prefixes. JSON string limit is 16 Mi code units per input. |

Each country entry has `cidr`, uppercase two-letter country `code`, `name` and optionally numeric country-level `lat` and `lon` together. Use a consistent representative point per country. Never supply device coordinates. Convert only confirmed countries, omitting unknowns, regional aliases and placeholders. ASN entries have `cidr`, positive numeric `asn` and `name`. Normalize inconsistent names before import. Invalid input rejects index creation. Retain no previous snapshot on failure. Load a valid source alone if the other is unavailable.

Lookups use longest matching prefix separately for each current source. Stale, future and missing inputs supply no matches. Exclude private and special ranges before either index, including the full IETF protocol blocks, multicast, documentation, mapped IPv6 and addresses outside the IPv6 global unicast 2000::/3 block. Revisit the conservative exclusions against the IANA [IPv4](https://www.iana.org/assignments/iana-ipv4-special-registry/iana-ipv4-special-registry.xhtml) and [IPv6](https://www.iana.org/assignments/iana-ipv6-special-registry/iana-ipv6-special-registry.xhtml) registries when refreshing the adapter. Registration cannot establish the physical location of an endpoint.

See [the synthetic example](../../features/geography/fixture.js) and [test instructions](../../features/geography/README.md).
