// The seam probe: the linkname surface for asking whether the runtime seam is live and for reading its
// lock/reach counters. Stdlib only -- no GoDES imports -- so it is the smallest module a bench can
// depend on to see what the overlay is doing, and the parent's export package depends on it for the
// state type it reports.
module github.com/lawRathod/GoDES/export/seam

go 1.27.3
