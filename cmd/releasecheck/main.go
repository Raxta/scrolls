// Command releasecheck verifies downloads from a trusted source checkout
// before the user extracts or runs any executable in the release.
package main

import (
	"errors"
	"fmt"
	"os"

	"scrolls/internal/release"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 2 && args[0] == "--check-key" {
		_, err := release.TrustedKey(args[1])
		return err
	}
	if len(args) != 4 {
		return errors.New("usage: releasecheck TAG REVISION PLATFORM DOWNLOAD_DIR")
	}
	key, err := release.TrustedKey(args[0])
	if err != nil {
		return err
	}
	_, err = release.VerifyDownload(key, args[0], args[1], args[2], args[3])
	if err == nil {
		fmt.Println("Release signature, platform and archive verified")
	}
	return err
}
