data "starlink_user_terminals" "fleet" {}

# Assigning is what actually pushes a configuration to hardware. The API applies
# it all or nothing: a failure leaves every router on its previous config.
resource "starlink_router_config_assignment" "portal" {
  config_id = starlink_router_config.portal.config_id

  router_ids = flatten([
    for terminal in data.starlink_user_terminals.fleet.user_terminals :
    [for router in terminal.routers : router.router_id]
  ])
}
