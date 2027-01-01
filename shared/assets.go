// Package shared embeds the same assets used by the mobile applications.
package shared

import _ "embed"

//go:embed assets/AppIcon.png
var Icon []byte

//go:embed config/playground-site-key.txt
var SiteKey string
