variable "guest_passphrase" {
  type      = string
  sensitive = true
  ephemeral = true
}

resource "cr1000_wifi_guest" "this" {
  enabled  = true
  ssid     = "Example-Guest"
  security = "wpa2"

  # Raise passphrase_wo_version to write passphrase_wo.
  passphrase_wo         = var.guest_passphrase
  passphrase_wo_version = 1
}
