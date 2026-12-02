// Command release builds, describes and signs Cloudify releases.
//
//	go run ./tools/release keygen <private-key-file>        prints the public key
//	go run ./tools/release build <version>                  builds all binaries into dist/
//	go run ./tools/release manifest <version> <notes.yaml>  writes dist/manifest.json
//	go run ./tools/release sign                             signs dist/manifest.json ($CLOUDIFY_RELEASE_KEY)
//	go run ./tools/release verify                           verifies dist/manifest.json(.sig) and checksums
package main

import (
	"fmt"
	"os"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	var err error
	switch os.Args[1] {
	case "keygen":
		need(3)
		err = keygen(os.Args[2])
	case "build":
		need(3)
		err = build(os.Args[2])
	case "manifest":
		need(4)
		err = manifest(os.Args[2], os.Args[3])
	case "sign":
		err = sign()
	case "verify":
		err = verify()
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "release:", err)
		os.Exit(1)
	}
}

func need(n int) {
	if len(os.Args) < n {
		usage()
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: release keygen <file> | build <version> | manifest <version> <notes.yaml> | sign | verify")
	os.Exit(2)
}
