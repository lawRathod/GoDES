# Security

GoDES runs real services and executes their code. A bug in a bench can expose a local file, a
port or a process, even though the simulation is isolated.

Please report a vulnerability privately through GitHub's **Security → Report a vulnerability**
advisory on `lawRathod/GoDES`. Do not open a public issue with a reproducer before a fix is
available.

The `k8s/` scenarios are lab manifests: they assume a disposable cluster and are not hardened for
multi-tenant use.
