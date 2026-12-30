// Command yoke-pack serves the message commands using pack interface 1.
package main

import (
	"fmt"
	"os"

	"github.com/qiangli/yoke/pkg/commandcobra"
	"github.com/qiangli/yoke/pkg/inboxcmd"
	"github.com/qiangli/yoke/pkg/mbcmd"
)

func main() {
	commandcobra.Start()
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "mb":
			os.Exit(mbcmd.Run(os.Args[2:], os.Stdout, os.Stderr))
		case "inbox":
			os.Exit(inboxcmd.Run(os.Args[2:], os.Stdout, os.Stderr))
		}
	}
	fmt.Fprintln(os.Stderr, "usage: yoke mb | inbox")
	os.Exit(2)
}
