package webassets

import "embed"

//go:embed index.html app.js app.css i18n.js assets
var FS embed.FS
