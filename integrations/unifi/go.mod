module github.com/StealthCat/FlowWatch/integrations/unifi

go 1.26.0

require (
	github.com/StealthCat/FlowWatch/contracts/api v0.0.0
	github.com/StealthCat/FlowWatch/integrations/identity v0.0.0
)

require (
	github.com/santhosh-tekuri/jsonschema/v6 v6.0.3 // indirect
	golang.org/x/net v0.65.0 // indirect
	golang.org/x/text v0.45.0 // indirect
)

replace (
	github.com/StealthCat/FlowWatch/contracts/api => ../../contracts/api
	github.com/StealthCat/FlowWatch/integrations/identity => ../identity
)
