# A router config that already exists on the account MUST be adopted by import.
# Recreating it would leave every dish assigned to it without a captive portal.
#
# The import id is the Starlink config id, which you can find with the
# starlink_router_config data source or in the Starlink console.
terraform import 'starlink_router_config.portal["beta"]' DVC_CFG-DF-00000000-0000-0000-0000-000000000000
terraform import 'starlink_router_config.portal["prod"]' DVC_CFG-DF-11111111-1111-1111-1111-111111111111
