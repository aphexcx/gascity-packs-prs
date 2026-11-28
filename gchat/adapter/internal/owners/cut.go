package owners

// Cut is what a text keeps when it leaves the adapter for an outside
// service.
func Cut(text string) string {
	if OneTimeCode(text) {
		return ""
	}
	return text
}
