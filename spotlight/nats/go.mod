// The NATS bench: a real embedded nats-server and a real nats.go client, inside a testing/synctest
// bubble, with the net seam as the only interception.
//
// Its own module for the same reason the other benches have one: nats-server's dependency graph must
// not have to agree with GoDES's. Note what is NOT here: no fake server. NATS implements its own
// protocol, so the bench studies the real thing — which is the answer to the question that stopped
// the asynq bench ("what protocol surface must the fake cover?": none, if you run the real server).
module github.com/lawRathod/GoDES/spotlight/nats

go 1.27.3

require (
	github.com/lawRathod/GoDES/core v0.0.0
	github.com/lawRathod/GoDES/export/seam v0.0.0
	github.com/lawRathod/GoDES/faults v0.0.0
	github.com/lawRathod/GoDES/net/fake v0.0.0
	github.com/lawRathod/GoDES/net/seam v0.0.0
	github.com/lawRathod/GoDES/seed v0.0.0
	github.com/lawRathod/GoDES/simtest v0.0.0
	github.com/lawRathod/GoDES/spotlight/runner v0.0.0
	github.com/nats-io/nats-server/v2 v2.15.3
	github.com/nats-io/nats.go v1.55.0
)

require (
	github.com/antithesishq/antithesis-sdk-go v0.9.0-default-no-op // indirect
	github.com/google/go-tpm v0.9.8 // indirect
	github.com/klauspost/compress v1.20.4 // indirect
	github.com/minio/highwayhash v1.0.4 // indirect
	github.com/nats-io/jwt/v2 v2.8.3 // indirect
	github.com/nats-io/nkeys v0.4.17 // indirect
	github.com/nats-io/nuid v1.0.1 // indirect
	golang.org/x/crypto v0.58.0 // indirect
	golang.org/x/sys v0.50.0 // indirect
	golang.org/x/time v0.16.0 // indirect
)

replace github.com/lawRathod/GoDES/core => ../../core

replace github.com/lawRathod/GoDES/faults => ../../faults

replace github.com/lawRathod/GoDES/net/fake => ../../net/fake

replace github.com/lawRathod/GoDES/net/seam => ../../net/seam

replace github.com/lawRathod/GoDES/export/seam => ../../export/seam

replace github.com/lawRathod/GoDES/simtest => ../../simtest

replace github.com/lawRathod/GoDES/spotlight/runner => ../runner

replace github.com/lawRathod/GoDES/seed => ../../seed
