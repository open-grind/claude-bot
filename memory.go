package claudebot

import (
	"embed"
	"io/fs"
)

//go:embed memory
var memory embed.FS

var Memory, _ = fs.Sub(memory, "memory")
