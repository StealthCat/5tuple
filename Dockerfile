FROM golang:1.27.5 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download && go mod verify
COPY collector/ ./collector/
RUN CGO_ENABLED=0 go build -mod=readonly -trimpath -o /flowwatch ./collector

FROM scratch
COPY --from=build /flowwatch /flowwatch
USER 65532:65532
ENTRYPOINT ["/flowwatch"]
