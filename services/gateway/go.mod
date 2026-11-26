module glassbox/services/gateway

go 1.23

require glassbox/lib v0.0.0

require (
	github.com/alecthomas/participle/v2 v2.0.0 // indirect
	github.com/biscuit-auth/biscuit-go/v2 v2.2.0 // indirect
	google.golang.org/protobuf v1.31.0 // indirect
	gopkg.in/yaml.v3 v3.0.1
)

replace glassbox/lib => ../../lib
