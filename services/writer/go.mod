module github.com/StealthCat/FlowWatch/services/writer

go 1.23.0

require (
	github.com/StealthCat/FlowWatch/storage/clickhouse v0.0.0
	github.com/santhosh-tekuri/jsonschema/v6 v6.0.3
)

require golang.org/x/text v0.14.0 // indirect

replace github.com/StealthCat/FlowWatch/storage/clickhouse => ../../storage/clickhouse
