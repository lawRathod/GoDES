// The fake transport: stdlib + core only. Any bench may depend on this module.
module github.com/lawRathod/GoDES/net/fake

go 1.27.3

require github.com/lawRathod/GoDES/core v0.0.0

replace github.com/lawRathod/GoDES/core => ../../core

replace github.com/lawRathod/GoDES/simtest => ../../simtest
