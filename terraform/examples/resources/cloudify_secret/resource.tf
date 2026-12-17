resource "cloudify_secret" "stripe" {
  name   = "STRIPE_KEY"
  scope  = "project"
  target = "shop/production"
  value  = var.stripe_key
}

variable "stripe_key" {
  type      = string
  sensitive = true
}
