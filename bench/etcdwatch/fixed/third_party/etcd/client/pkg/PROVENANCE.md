# Provenance

Upstream: `go.etcd.io/etcd/client/pkg/v3@v3.6.2` from
`https://github.com/etcd-io/etcd` tag `server/v3.6.2`.

This directory is the upstream module copied verbatim, except for:

- `transport/keepalive_listener.go`, patched by
  `bench/etcdwatch/patch/etcd-keepalive-over-seam.patch`. The patch makes etcd
  serve a GoDES simulated connection without kernel keepalive instead of
  refusing it with `ErrNotTCP`; real `*net.TCPConn` connections take the
  unmodified path.
- `go.mod`: the `go` and `toolchain` directives are set to `1.27.3` / `go1.27.4` to match the
  repository. The rest of the module metadata is unchanged.

The upstream `LICENSE` (Apache-2.0) is kept in this directory.
