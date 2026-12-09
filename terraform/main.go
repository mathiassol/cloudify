// Command terraform-provider-cloudify is the Terraform provider for Cloudify.
package main

import (
	"context"
	"flag"
	"log"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"

	"github.com/mathiassol/cloudify/terraform/internal/provider"
)

var version = "dev"

func main() {
	debug := flag.Bool("debug", false, "run with support for debuggers")
	flag.Parse()
	err := providerserver.Serve(context.Background(), provider.New(version), providerserver.ServeOpts{
		Address: "registry.terraform.io/mathiassol/cloudify",
		Debug:   *debug,
	})
	if err != nil {
		log.Fatal(err)
	}
}
