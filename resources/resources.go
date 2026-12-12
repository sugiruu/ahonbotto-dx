// Package resources contains the original bot's static media.
package resources

import "embed"

// FS contains the audio clips and image shipped with the executable.
//
//go:embed audio/ayaya.webm audio/jeff.webm audio/seinfeld.webm audio/yee.webm audio/yee-xp.webm images/karen.png
var FS embed.FS
