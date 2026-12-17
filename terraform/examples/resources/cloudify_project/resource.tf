# A project from a project file (cloudify projects export shop > shop.cloudify.yaml).
resource "cloudify_project" "shop" {
  config = file("${path.module}/shop.cloudify.yaml")
  prune  = true # remove pods and endpoints the file leaves out
}

# Or written inline.
resource "cloudify_project" "blog" {
  config = yamlencode({
    project      = "blog"
    environments = ["production"]
    pods = [{
      name  = "ghost"
      image = "ghost:5-alpine"
      ports = [{ port = 2368 }]
    }]
    endpoints = [{
      host = "blog.example.dev"
      pod  = "ghost"
      port = 2368
    }]
  })
}
