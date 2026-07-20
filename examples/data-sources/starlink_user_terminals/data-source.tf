data "starlink_user_terminals" "fleet" {}

# Dishes whose routers are not on the captive-portal config yet.
output "unconfigured_routers" {
  value = flatten([
    for terminal in data.starlink_user_terminals.fleet.user_terminals : [
      for router in terminal.routers : {
        terminal = terminal.device_id
        router   = router.router_id
      } if router.config_id == null
    ]
  ])
}
