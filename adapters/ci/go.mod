module github.com/bigbadbyte/runbox/adapters/ci

go 1.27.3

require (
	github.com/bigbadbyte/runbox v0.0.0
	github.com/santhosh-tekuri/jsonschema/v6 v6.0.3
	golang.org/x/crypto v0.59.0
	golang.org/x/sys v0.50.0
	gopkg.in/yaml.v3 v3.0.1
)

require golang.org/x/text v0.44.0 // indirect

replace github.com/bigbadbyte/runbox => ../..
