module github.com/StealthCat/FlowWatch/mocks/api

go 1.25.0

require github.com/StealthCat/FlowWatch/contracts/api v0.0.0

require (
	github.com/santhosh-tekuri/jsonschema/v6 v6.0.3 // indirect
	golang.org/x/text v0.39.0 // indirect
)

replace github.com/StealthCat/FlowWatch/contracts/api => ../../contracts/api
