# No access control rules: access control is off.
resource "cr1000_access_controls" "this" {
  rules = []
}

# Or rules, which name network objects, port rules and schedule rules that
# must exist first:
resource "cr1000_access_controls" "kids" {
  rules = [
    { network_object = "Kids", services = ["HTTP", "HTTPS"], schedule = "Bedtime" },
    { device_ip = "192.168.1.60" },
  ]

  depends_on = [cr1000_network_objects.kids, cr1000_schedules.bedtime]
}
