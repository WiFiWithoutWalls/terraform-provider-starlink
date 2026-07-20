# Read an existing configuration, e.g. one created before this provider existed.
#
# Starlink masks secret material on read: the TLS private key comes back as
# bullet characters, never a usable key. Never feed a value read here into a
# write.
data "starlink_router_config" "existing" {
  config_id = "DVC_CFG-DF-00000000-0000-0000-0000-000000000000"
}

output "existing_nickname" {
  value = data.starlink_router_config.existing.nickname
}
