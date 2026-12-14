# No prioritized devices: whatever else is added on the router is removed.
resource "cr1000_wifi_qos" "this" {
  devices = []
}

# Or up to three, highest priority first:
resource "cr1000_wifi_qos" "gaming" {
  devices = ["aa:bb:cc:dd:ee:01", "aa:bb:cc:dd:ee:02"]
}
