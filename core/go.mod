module github.com/lawRathod/GoDES/core

go 1.27.3

// simtest is used by core's tests only, but a requirement is inherited by
// consumers: keeping the sub-modules' require lines empty of THIRD-PARTY
// modules is what lets a bench with its own dependency graph depend on the
// transport without inheriting GoDES's dependency graph.
require github.com/lawRathod/GoDES/simtest v0.0.0

replace github.com/lawRathod/GoDES/simtest => ../simtest
