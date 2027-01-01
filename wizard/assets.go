package main

import "embed"

//go:embed web client
var embeddedAssets embed.FS
