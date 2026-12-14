resource "cr1000_dns" "this" {
  # Every local host record: one the configuration doesn't name is removed.
  records = [
    { host_name = "nas", address = "192.168.1.20" },
    { host_name = "nas", address = "fd00:1::20" },
  ]

  rebind_protection = true
  # Every exception: the presets, and up to six other private ranges.
  rebind_exceptions = ["127.0.0.0/8", "192.168.1.0/24"]
}
