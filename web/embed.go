package webassets

import "embed"

//go:embed index.html app.js app.css i18n.js assets vendor
var FS embed.FS
