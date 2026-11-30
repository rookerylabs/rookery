//go:build js && wasm

package main

import "syscall/js"

func main() {
	fn := js.FuncOf(func(_ js.Value, args []js.Value) any {
		if len(args) < 2 {
			return ConvertJSON("", "")
		}
		return ConvertJSON(args[0].String(), args[1].String())
	})
	defer fn.Release()
	js.Global().Set("rookeryConvert", fn)
	// Keep the Go WASM runtime alive for browser calls.
	select {}
}
