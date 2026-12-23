# All images of a release. `docker buildx bake` builds them for this machine, the release workflow also publishes them.
#
#   VERSION=0.3.0 docker buildx bake              all
#   VERSION=0.3.0 docker buildx bake web-console  one

variable "REGISTRY" { default = "ghcr.io/z-fenix" }
variable "VERSION" { default = "dev" }
variable "REVISION" { default = "" }
variable "PLATFORMS" { default = "linux/amd64,linux/arm64" }

# What the chart installs, and PostgreSQL with the extensions and the backup tool that the platform needs.
group "default" {
  targets = ["ontology", "pipeline-runner", "migrate", "runtime-python", "runtime-typescript", "web", "postgres"]
}

target "image" {
  platforms = split(",", PLATFORMS)
  labels = {
    "org.opencontainers.image.source"   = "https://github.com/z-fenix/ontology-go"
    "org.opencontainers.image.version"  = VERSION
    "org.opencontainers.image.revision" = REVISION
  }
}

target "ontology" {
  inherits = ["image"]
  target   = "ontology"
  args     = { VERSION = VERSION }
  tags     = ["${REGISTRY}/ontology:${VERSION}"]
}

target "pipeline-runner" {
  inherits = ["image"]
  context  = "pipeline-runner"
  tags     = ["${REGISTRY}/ontology-pipeline-runner:${VERSION}"]
}

target "migrate" {
  inherits = ["image"]
  target   = "migrate"
  tags     = ["${REGISTRY}/ontology-migrate:${VERSION}"]
}

target "runtime" {
  matrix   = { language = ["python", "typescript"] }
  name     = "runtime-${language}"
  inherits = ["image"]
  context  = "runtimes/${language}"
  tags     = ["${REGISTRY}/ontology-runtime-${language}:${VERSION}"]
}

# The addresses of a deployment come from /config.js, see deploy/helm/ontology/templates/frontends.yaml.
target "web" {
  matrix = { app = [
    { name = "console", dir = "console" },
    { name = "mro", dir = "mro-app" },
    { name = "supply-chain", dir = "supply-chain-app" },
    { name = "enterprise-workbench", dir = "enterprise-workbench" },
  ] }
  name       = "web-${app.name}"
  inherits   = ["image"]
  dockerfile = "web/Dockerfile"
  args = {
    APP_DIR    = "web/${app.dir}"
    NGINX_CONF = "deploy/dev/nginx/${app.dir}.conf"
  }
  tags = ["${REGISTRY}/ontology-web-${app.name}:${VERSION}"]
}

target "postgres" {
  inherits   = ["image"]
  dockerfile = "deploy/dev/postgres.Dockerfile"
  tags       = ["${REGISTRY}/ontology-postgres:${VERSION}"]
}
