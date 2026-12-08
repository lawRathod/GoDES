// The runtime net seam adapter, on top of the fake transport.
module github.com/lawRathod/GoDES/net/seam

go 1.27.3

require github.com/lawRathod/GoDES/core v0.0.0

require github.com/lawRathod/GoDES/faults v0.0.0

require github.com/lawRathod/GoDES/export/seam v0.0.0

replace github.com/lawRathod/GoDES/core => ../../core

replace github.com/lawRathod/GoDES/faults => ../../faults

replace github.com/lawRathod/GoDES/export/seam => ../../export/seam

require github.com/lawRathod/GoDES/net/fake v0.0.0

replace github.com/lawRathod/GoDES/net/fake => ../fake

replace github.com/lawRathod/GoDES/simtest => ../../simtest
