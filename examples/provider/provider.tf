terraform {
  required_providers {
    starlink = {
      source = "wifiwithoutwalls/starlink"
    }
  }
}

# Credentials come from STARLINK_CLIENT_ID / STARLINK_CLIENT_SECRET, so no
# secret ever appears in configuration or state.
provider "starlink" {}
