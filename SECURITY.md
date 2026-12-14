# Security

GoDES runs real services and executes their code. A bug in a bench can expose a local file, a
port or a process, even though the simulation isolates network, disk and identity.

Please report a vulnerability privately through GitHub's **Security → Report a vulnerability**
advisory on `lawRathod/GoDES`. Do not open a public issue with a reproducer before a fix is
available.

The etcd and Temporal benches embed real servers and, in the Temporal multinode layout, a real
SQLite database in the harness process. Treat a bench run as running the system it hosts.
