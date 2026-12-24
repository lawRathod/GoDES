// Package etcdwatch runs a three-member etcd v3 cluster with a Kubernetes
// style watch workload over a multi-endpoint client, and judges the etcd watch
// guarantees with Antithesis SDK assertions. The world is etcd issue #20221:
// future-revision watches on members that can lag behind a snapshot, with
// client failover between members. The etcd version is supplied by the
// importing module: bench/etcdwatch pins v3.6.1 and bench/etcdwatch/fixed pins
// the v3.6.2 control using the same world, workload and checks.
package etcdwatch
