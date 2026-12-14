variable "moca_password" {
  type      = string
  sensitive = true
  ephemeral = true
}

resource "cr1000_coax" "this" {
  mtu_mode        = "automatic"
  privacy_enabled = true

  # Raise password_wo_version to write password_wo.
  password_wo         = var.moca_password
  password_wo_version = 1
}
