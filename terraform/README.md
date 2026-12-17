# Terraform provider for Cloudify

Manage [Cloudify](https://github.com/mathiassol/cloudify) projects (pods, endpoints,
variables) and secrets with Terraform.

```hcl
terraform {
  required_providers {
    cloudify = {
      source = "mathiassol/cloudify"
    }
  }
}

provider "cloudify" {
  url   = "https://console.example.dev"   # or CLOUDIFY_URL
  token = var.cloudify_token              # or CLOUDIFY_TOKEN (Account → Access tokens)
}

resource "cloudify_project" "shop" {
  config = file("${path.module}/shop.cloudify.yaml")
}
```

Documentation: the [Terraform Registry page](https://registry.terraform.io/providers/mathiassol/cloudify/latest/docs)
and [Config as code](https://mathiassol.github.io/cloudify/features/config-as-code) in the Cloudify docs.

This repository is published from the `terraform/` folder of the Cloudify repository; send
changes there.
