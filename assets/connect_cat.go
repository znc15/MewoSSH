package assets

import _ "embed"

//go:embed connect_cat.webp
var connectCatWebP []byte

// ConnectCatWebP returns the embedded WebP bytes for the shared connection illustration.
func ConnectCatWebP() []byte { return connectCatWebP }
