//go:build bindings

package main

import (
	"os"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
)

func main() {
	if err := wails.Run(&options.App{
		Bind: []interface{}{
			NewApp(),
		},
	}); err != nil {
		os.Exit(1)
	}
}
