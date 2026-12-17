terraform {
  required_providers {
    cloudify = {
      source = "mathiassol/cloudify"
    }
  }
}

# Or set CLOUDIFY_URL and CLOUDIFY_TOKEN.
provider "cloudify" {
  url   = "https://console.example.dev"
  token = var.cloudify_token # Account → Access tokens in the console
}

variable "cloudify_token" {
  type      = string
  sensitive = true
}
