module github.com/lawRathod/GoDES/core

go 1.27.3

// Keep the module's require lines free of third-party modules: a bench in its
// own module depends on this one, and must not inherit GoDES's dependency
// graph through it.
