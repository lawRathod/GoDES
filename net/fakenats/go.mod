// Isolated because it needs nats + tasqueue; keeps those out of net/fake.
module github.com/lawRathod/GoDES/net/fakenats

go 1.27.3

require (
	github.com/lawRathod/tasqueue v0.1.4-0.20260923133745-27c30787be79
	github.com/nats-io/nats.go v1.51.0
)

replace github.com/lawRathod/GoDES/core => ../../core

require (
	github.com/go-logr/logr v1.2.3 // indirect
	github.com/go-logr/stdr v1.2.2 // indirect
	github.com/google/uuid v1.3.0 // indirect
	github.com/klauspost/compress v1.18.6 // indirect
	github.com/nats-io/nkeys v0.4.16 // indirect
	github.com/nats-io/nuid v1.0.1 // indirect
	github.com/robfig/cron/v3 v3.0.1 // indirect
	github.com/vmihailenco/msgpack/v5 v5.3.5 // indirect
	github.com/vmihailenco/tagparser/v2 v2.0.0 // indirect
	go.opentelemetry.io/otel v1.9.0 // indirect
	go.opentelemetry.io/otel/sdk v1.9.0 // indirect
	go.opentelemetry.io/otel/trace v1.9.0 // indirect
	golang.org/x/crypto v0.52.0 // indirect
	golang.org/x/sys v0.45.0 // indirect
)

replace github.com/lawRathod/GoDES/net/fake => ../fake

replace github.com/lawRathod/GoDES/simtest => ../../simtest
