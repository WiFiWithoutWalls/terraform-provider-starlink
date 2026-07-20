########################################################################
# One certificate and one router config PER ENVIRONMENT.
#
# The portal hosts are the only domains whose TLS we manage: they are served by
# the routers themselves. The App Hosting domains get managed SSL from Google,
# and the mail domain hosts no TLS service of ours.
#
# Each environment gets its OWN certificate. Sharing one is what let a beta dish
# and a production dish answer to the same hostname.
########################################################################

locals {
  portal_envs = {
    beta = {
      domain   = "portal.beta.wifiwithoutwalls.com"
      api_host = "beta.wifiwithoutwalls.com"
    }
    prod = {
      domain   = "portal.wifiwithoutwalls.com"
      api_host = "wifiwithoutwalls.com"
    }
  }

  # Hosts a sandboxed client may always reach: the portal's own backend, the
  # payment processor, and the messaging apps that should keep working before a
  # client is released from the sandbox.
  shared_allow_list = [
    "js.stripe.com",
    "api.stripe.com",
    "m.stripe.com",
    "gateway.icloud.com",
    "push.apple.com",
    "courier.push.apple.com",
    "jibe.google.com",
    "instantmessaging-pa.googleapis.com",
    "g.whatsapp.net",
    "mmg.whatsapp.net",
    "media.whatsapp.net",
    "chat.signal.org",
    "storage.signal.org",
    "cdn.signal.org",
    "cdn2.signal.org",
  ]

  # OS captive-portal probe hosts. Pinning these to the router is what makes the
  # portal sheet pop automatically when a device joins.
  captive_probe_hosts = [
    "captive.apple.com",
    "gsp-ssl.ls.apple.com",
    "connectivitycheck.gstatic.com",
    "www.gstatic.com",
    "www.msftconnecttest.com",
    "detectportal.firefox.com",
  ]
}

# Issuance and renewal happen in the same apply as the router config, so there
# is no separate renewal job pushing certificates in behind Terraform's back.
resource "acme_certificate" "portal" {
  for_each = local.portal_envs

  account_key_pem = acme_registration.main.account_key_pem
  common_name     = each.value.domain

  dns_challenge {
    provider = "gcloud"
  }
}

resource "starlink_local_content" "portal" {
  for_each = local.portal_envs

  filename = "wow-portal-${each.key}.html"
  source   = "${path.module}/portal-${each.key}.html"
}

resource "starlink_router_config" "portal" {
  for_each = local.portal_envs

  nickname = "WoW Portal (${each.key})"

  network {
    # The WiFi is open; the sandbox is the gate. Clients reach only the portal
    # until they prove they belong to the rental.
    landing         = "https://${each.value.domain}"
    sandbox_enabled = true

    sandbox_domain_allow_list = distinct(concat(
      [each.value.api_host, "wifiwithoutwalls.com"],
      local.shared_allow_list,
    ))

    basic_service_set {
      ssid = "WiFiWithoutWalls.com"
      band = "RF_2GHZ"
    }

    basic_service_set {
      ssid = "WiFiWithoutWalls.com"
      band = "RF_5GHZ"
    }

    dns_static_entry {
      domains   = local.captive_probe_hosts
      addresses = ["192.168.1.1"]
    }
  }

  http_server {
    domain_name = each.value.domain

    # PEM in. The base64 encoding the API wants is applied internally.
    #
    # domain_name, tls_cert, and tls_key all travel in ONE update call, so
    # renaming the hostname moves the certificate with it atomically instead of
    # needing overlapping SANs to avoid an outage window.
    tls_cert = acme_certificate.portal[each.key].certificate_pem
    tls_key  = acme_certificate.portal[each.key].private_key_pem

    file_content_id              = starlink_local_content.portal[each.key].file_content_id
    file_content_hash            = starlink_local_content.portal[each.key].file_content_hash
    access_control_allow_origins = ["https://${each.value.api_host}"]
  }

  # Top-level keys this provider does not model, chiefly the apply* flags that
  # tell the router which sections of the config to actually apply.
  additional_config_json = jsonencode({
    setupComplete                           = true
    disableSetWifiConfigFromController      = true
    applySetupComplete                      = true
    applyNetworks                           = true
    applyHttpServer                         = true
    applyChannel2ghz                        = true
    applyChannel5ghz                        = true
    applyChannel5ghzHigh                    = true
    applyBypassMode                         = true
    applyDfsEnabled                         = true
    applyHtBandwidth2ghz                    = true
    applyHtBandwidth5ghz                    = true
    applyVhtBandwidth                       = true
    applyDisableMeshOnboarding              = true
    applyOutdoorMode                        = true
    applyDisable2ghz                        = true
    applyDisable5ghz                        = true
    applyDisable5ghzHigh                    = true
    applyPinCountryCode                     = true
    applyDisablePendingUpdateReboot         = true
    applyDisableSetWifiConfigFromController = true
    applyDisableWirelessMeshOnboarding      = true
    applyAssetClass                         = true
    applyOnlyOverflightCountries            = true
    applyUnbridgedEthPorts                  = true
    applyForeflightEnabled                  = true
  })
}
