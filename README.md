# FlowWatch

FlowWatch is a passive network visibility project. The first milestone is to find out what a single gateway actually exports over IPFIX. The collector reports aggregate counts only. It does not keep conversations or expose a web service.

- [Run the pilot](docs/pilot.md)
- [Summary format and synthetic example](docs/summary-v1.md)
- [Dashboard assignment](docs/tasks/dashboard.md)
- [Lab validation assignment](docs/tasks/lab.md)

Use one repository with independently buildable components. The collector lives in `collector/`. The dashboard and lab harness can evolve separately under `dashboard/` and `lab/`. Agree on changes to the versioned summary before changing either end.

Keep site addresses, configuration, credentials, captures, and live logs outside Git. Use synthetic examples in tests and reviews.
