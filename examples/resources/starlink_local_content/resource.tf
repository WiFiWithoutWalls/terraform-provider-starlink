# The captive portal page the routers serve from their local HTTPS server.
#
# Content addressed: the hash is computed locally at plan time, so an unchanged
# page produces no diff and no upload. That matters because every upload mints a
# new content id, and pointing the router config at it pushes to every router on
# that config.
resource "starlink_local_content" "portal" {
  filename = "wow-portal.html"
  source   = "${path.module}/portal.html"
}

# Inline content works too, for a page small enough to keep in configuration.
resource "starlink_local_content" "maintenance" {
  filename = "maintenance.html"
  content  = "<!doctype html><title>Back shortly</title><h1>Back shortly</h1>"
}
