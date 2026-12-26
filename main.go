package main

import (
	"os"

	"github.com/RPCU/party/cmd"
)

func main() {
	os.Exit(cmd.Execute(os.Args[1:]))
}
