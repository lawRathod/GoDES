// Package cockroach is the CockroachDB bench: a real single-node CockroachDB server, started
// in-process through CockroachDB's own test-server constructor, its Pebble store on the node's
// simulated disk, and a database/sql client that speaks pgwire to it over the simulated network.
//
// The drive creates one table, sends one INSERT per row and reads the table back. The checks say
// whether every acknowledged row came back with its value and whether any row appeared that was
// never written.
//
// What this bench does not yet claim: there is no fault cell, no multi-node cluster, no time
// series (SamplesNote says so) and no determinism claim. CockroachDB holds process-global state,
// so the bench runs one bubble per process.
//
// CockroachDB is not fetchable as an ordinary Go module: its releases do not check in their
// generated code (protobufs, stringers, the SQL parser), and the module proxy stops at v20.2. The
// bench module therefore replaces github.com/cockroachdb/cockroach with ./third_party/cockroach, a
// release checkout with its generated Go code in place; README.md says how to make one.
package cockroach
