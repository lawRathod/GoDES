// The run-seed resolver: one place that answers "which run is this", so every leg resolves the
// same seed the same way (ADR-122). Its own module for the same reason core and net/* are: a bench in
// its own module must be able to read the run seed without depending on all of GoDES.
module github.com/lawRathod/GoDES/seed

go 1.27.3
