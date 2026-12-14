# Provenance

Upstream: `go.etcd.io/etcd/client/pkg/v3@v3.7.2` from
`https://github.com/etcd-io/etcd` tag `v3.7.2`.

This directory is the upstream module copied verbatim, except for:

- `transport/keepalive_listener.go`, patched by
  `bench/etcd/patch/etcd-keepalive-over-seam.patch`. The patch makes etcd serve a
  GoDES simulated connection without kernel keepalive instead of refusing it with
  `ErrNotTCP`; real `*net.TCPConn` connections take the unmodified path.
- `go.mod`: the `go` and `toolchain` directives are set to `1.27.3` / `go1.27.4` to match the
  repository. The rest of the module metadata is unchanged.

The upstream `LICENSE` (Apache-2.0) is kept in this directory.

To regenerate after an etcd bump, copy the module from the module cache, apply the
patch, and update this note:

```sh
MOD=$(go env GOMODCACHE)/go.etcd.io/etcd/client/pkg/v3@v3.7.2
rm -rf bench/etcd/third_party/etcd/client/pkg
mkdir -p bench/etcd/third_party/etcd/client/pkg
cp -a "$MOD/." bench/etcd/third_party/etcd/client/pkg/
chmod -R u+w bench/etcd/third_party/etcd/client/pkg
patch -p1 -d bench/etcd/third_party/etcd \
  -i bench/etcd/patch/etcd-keepalive-over-seam.patch
go mod edit -go=1.27.3 -toolchain=go1.27.4 \
  bench/etcd/third_party/etcd/client/pkg/go.mod
```
