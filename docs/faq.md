# FAQ

### Is this just `testing/synctest`?

No. `synctest` gives virtual time and quiescence; it does not pin *who runs next*. Go 1.25+
randomises the remaining scheduling decisions. GoDES adds a generated runtime overlay, a simulated
network, fault planes and a bench/record layer. `synctest` is the substrate, not the product.

### Is this Jepsen?

No. Jepsen drives a real cluster and checks histories; GoDES runs real code on a simulated clock
and network, which is how it can replay a rare interleaving. The Kubernetes scenarios are the
reality check, not the main instrument.

### Can I run my own service?

If it is Go and can run inside a `synctest` bubble, possibly. The hard parts are process-global
state, a real clock, a listener that insists on a `*net.TCPConn`, and dependencies that spawn
goroutines outside the bubble. See `spotlight/*/doc.go` for the workarounds each system needed.

### Why is the seed not enough to reproduce a run?

It is, if the source, the overlay, the cell and the seed are the same. The record carries all
four. A seed without the build is not a reproduction.

### Why are some numbers from a cluster?

Because a model can be wrong. The cluster leg exists to show which findings survive real TCP, a
real scheduler and a real clock. It has no fingerprint, so it is reported as `N` repetitions.

### What is "metastability" here?

A state that outlasts the trigger that started it, held in place by a feedback loop in the
deployment. The thesis distinguishes it from a latch (needs an operator to leave), a transient
(ends with the trigger) and a permanent loss. [Limits](limits.md) says what is not claimed.

### Why does `make docs` need Python?

The narrative site uses MkDocs Material. The API reference is pure Go: `make docs-api` runs
`pkgsite`, which opens a local `pkg.go.dev`-style site.
