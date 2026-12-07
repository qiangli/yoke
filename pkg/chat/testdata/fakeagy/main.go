package main

import (
	"fmt"
	"os"
	"time"
)

func main() {
	if len(os.Args) != 2 || os.Args[1] != "models" || os.Getenv("AGY_CONFIG_DIR") == "" {
		os.Exit(92)
	}
	fmt.Fprintln(os.Stderr, "private diagnostic")
	switch os.Getenv("FAKE_AGY_MODE") {
	case "exit":
		os.Exit(91)
	case "timeout":
		time.Sleep(time.Minute)
	case "rows":
		fmt.Println("gemini-test\tGemini Test")
	}
}
