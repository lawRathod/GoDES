package runtime

//go:nosplit
func dstAdopt(bp **synctestBubble) {
	if *bp == nil {
		*bp = getg().bubble
	}
}
