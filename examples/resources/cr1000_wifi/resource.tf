variable "wifi_passphrase" {
  type      = string
  sensitive = true
  ephemeral = true
}

locals {
  # With SON on, every band has one name, broadcast switch and MAC
  # Authentication list, and the 2.4 and 5 GHz bands one security.
  network = {
    enabled            = true
    ssid               = "Example"
    broadcast          = true
    mac_authentication = { enabled = false, mode = "deny", addresses = [] }
  }
}

resource "cr1000_wifi" "this" {
  son_enabled = true
  band_24ghz  = merge(local.network, { security = "wpa2wpa3" })
  band_5ghz   = merge(local.network, { security = "wpa2wpa3" })
  band_6ghz   = merge(local.network, { security = "wpa3", wmm_power_save = false })

  # With SON on, one passphrase serves every band. Raise
  # passphrase_24ghz_wo_version to write it.
  passphrase_24ghz_wo         = var.wifi_passphrase
  passphrase_24ghz_wo_version = 1
}
