# Images for the private stack. Build context: the repository root.
# The dashboard, configuration and scripts are part of the images, so nothing here is mounted from the checkout.
FROM golang:1.27.5@sha256:3e9fdd830830e9c6005d172aefd8a14aa1fd193c9975c6cb244b7810173f6d1a AS go
ARG GOPROXY=https://proxy.golang.org,direct
ENV CGO_ENABLED=0 GOTOOLCHAIN=local GOFLAGS="-mod=readonly -trimpath" GOPROXY=$GOPROXY
RUN mkdir -p /out/data
WORKDIR /src

FROM go AS relay-build
COPY deploy/relay/ deploy/relay/
RUN cd deploy/relay && go build -o /out/flowwatch-relay .

FROM go AS collector-build
COPY go.mod go.sum ./
RUN go mod download && go mod verify
COPY collector/ collector/
RUN go build -o /out/flowwatch ./collector

FROM go AS history-build
COPY services/summary/ services/summary/
RUN cd services/summary && go mod download && go mod verify && go build -o /out/flowwatch-history ./cmd/flowwatch-history

FROM go AS api-build
# The root module, alerts and saved views are for optional API routes, which need flags that this stack does not set.
COPY go.mod go.sum ./
COPY features/alerts/ features/alerts/
COPY features/saved-views/ features/saved-views/
COPY services/alerts/ services/alerts/
COPY contracts/ contracts/
COPY services/summary/ services/summary/
COPY api/ api/
RUN cd api && go mod download && go mod verify \
 && go build -o /out/flowwatch-api ./cmd/flowwatch-api && go build -o /out/flowwatch-accounts ./auth/cmd/flowwatch-accounts

FROM go AS store-build
COPY storage/clickhouse/ storage/clickhouse/
COPY services/writer/ services/writer/
RUN cd services/writer && go mod download && go mod verify && go build -o /out/flowwatch-store .

FROM busybox:1.37-musl@sha256:ab3c17bffe320906cb217e1ef8d840a2c188a4a133b53216f6f10acb6360981d AS preflight
COPY --chmod=0444 deploy/preflight.sh /preflight.sh
USER 65534:65534
ENTRYPOINT ["sh", "/preflight.sh"]

FROM scratch AS collector
COPY --from=collector-build /out/flowwatch /flowwatch
COPY --from=relay-build /out/flowwatch-relay /flowwatch-relay
USER 65532:65532
ENTRYPOINT ["/flowwatch-relay", "run", "/run/summary/pipe", "/flowwatch"]

FROM scratch AS history
COPY --from=history-build /out/flowwatch-history /flowwatch-history
COPY --from=relay-build /out/flowwatch-relay /flowwatch-relay
COPY --from=go --chown=65531:65531 --chmod=0700 /out/data /var/lib/flowwatch
USER 65531:65532
ENTRYPOINT ["/flowwatch-relay", "read", "/run/summary/pipe", "/flowwatch-history", "ingest", "-db", "/var/lib/flowwatch/history.db"]

FROM scratch AS api
COPY --from=api-build /out/flowwatch-api /out/flowwatch-accounts /
COPY contracts/api/openapi.json /contracts/api/
COPY contracts/flow-v1/schema.json /contracts/flow-v1/
COPY --from=go --chown=65531:65531 --chmod=0700 /out/data /var/lib/flowwatch
COPY --from=go --chown=65531:65531 --chmod=0700 /out/data /var/lib/accounts
USER 65531:65531
ENTRYPOINT ["/flowwatch-api", "-contracts", "/contracts/api"]

FROM scratch AS store
COPY --from=store-build /out/flowwatch-store /flowwatch-store
COPY --from=relay-build /out/flowwatch-relay /flowwatch-relay
# Docker gives the new volume for the detail record this owner. Everyone may read it, only this user may change it.
COPY --from=go --chown=65533:65533 --chmod=0755 /out/data /var/lib/flowwatch-detail
USER 65533:65533
ENTRYPOINT ["/flowwatch-store"]

# Only what the live pages use. The simulated account pages, demos, tests and screenshots stay out.
FROM busybox:1.37-musl@sha256:ab3c17bffe320906cb217e1ef8d840a2c188a4a133b53216f6f10acb6360981d AS pages
COPY dashboard/ /srv/
COPY deploy/proxy/default.conf.template /templates/
RUN cd /srv && rm -rf account/index.html account/account.css account/account.js account/session.js account/oidc shell/index.html shell/demo.js \
 && find . -depth \( -name tests -o -name screenshots \) -exec rm -rf {} \; \
 && find . \( -name '*.md' -o -name '*.json' -o -name 'preview.*' -o -name 'synthetic.*' -o -name 'demo.*' -o -name 'gallery.*' -o -name '*.test.*' \) -delete \
 && find /srv /templates -type d -exec chmod 0555 {} \; && find /srv /templates -type f -exec chmod 0444 {} \;

FROM nginxinc/nginx-unprivileged:1.29-alpine@sha256:0c79d56aee561a1d81c63f00eee5fb5fe29279560cdc55e91425133104c7fbe6 AS proxy
COPY --from=pages /srv /srv
COPY --from=pages /templates /etc/nginx/templates
USER 65530:65530

FROM clickhouse/clickhouse-server:25.8@sha256:0152dd511befe6a2c2ef53e930726179669b08116da78500b37c51c96ff5ee77 AS clickhouse
COPY --chmod=0444 storage/clickhouse/server/flowwatch.xml deploy/storage/private.xml /etc/clickhouse-server/config.d/
COPY --chmod=0444 deploy/storage/provision.sh /provision.sh
ENV CLICKHOUSE_SKIP_USER_SETUP=1
USER 101:101
