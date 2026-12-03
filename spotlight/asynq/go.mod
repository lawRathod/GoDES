// The asynq bench: a real asynq server and client over a simulated redis, inside a testing/synctest
// bubble, driven by the insight layer.
//
// Its own module for the same reason the other benches have one: asynq's dependency graph
// (go-redis, google/uuid, robfig/cron…) must not have to agree with GoDES's, and the bench needs only
// the insight layer, the fault vocabulary, the seam and the fake redis server.
//
// The requires are maintained BY HAND: the bubble tests carry a build tag, so `go mod tidy` cannot
// see their imports and removes the very modules they need (the trap that bit runtime_overlay/check
// and spotlight/etcd), and replaces do not propagate to consumers, so every module a dependency
// requires needs its own line here.
module github.com/lawRathod/GoDES/spotlight/asynq

go 1.27.3

require (
	github.com/alicebob/miniredis/v2 v2.40.0
	github.com/hibiken/asynq v0.26.0
	github.com/lawRathod/GoDES/core v0.0.0
	github.com/lawRathod/GoDES/export/seam v0.0.0
	github.com/lawRathod/GoDES/net/seam v0.0.0
	github.com/lawRathod/GoDES/seed v0.0.0
	github.com/lawRathod/GoDES/spotlight/runner v0.0.0
)

require (
	github.com/cespare/xxhash/v2 v2.3.0 // indirect
	github.com/dgryski/go-rendezvous v0.0.0-20200823014737-9f7001d12a5f // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/lawRathod/GoDES/faults v0.0.0 // indirect
	github.com/lawRathod/GoDES/net/fake v0.0.0 // indirect
	github.com/redis/go-redis/v9 v9.14.1 // indirect
	github.com/robfig/cron/v3 v3.0.1 // indirect
	github.com/spf13/cast v1.10.0 // indirect
	github.com/yuin/gopher-lua v1.1.1 // indirect
	golang.org/x/sys v0.45.0 // indirect
	golang.org/x/time v0.14.0 // indirect
	google.golang.org/protobuf v1.36.10 // indirect
)

replace github.com/lawRathod/GoDES/core => ../../core

replace github.com/lawRathod/GoDES/faults => ../../faults

replace github.com/lawRathod/GoDES/net/fake => ../../net/fake

replace github.com/lawRathod/GoDES/net/seam => ../../net/seam

replace github.com/lawRathod/GoDES/simtest => ../../simtest

replace github.com/lawRathod/GoDES/spotlight/runner => ../runner

replace github.com/lawRathod/GoDES/export/seam => ../../export/seam

replace github.com/lawRathod/GoDES/seed => ../../seed
