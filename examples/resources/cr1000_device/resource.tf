# A device the router hasn't identified takes one of the Device Types modal's
# types.
resource "cr1000_device" "printer" {
  mac      = "00:11:22:aa:bb:cc"
  name     = "Office-Printer"
  type     = "print_server"
  location = "Office"
  mobility = "stationary"
}

# One it has identified takes an icon name.
resource "cr1000_device" "doorbell" {
  mac  = "00:11:22:aa:bb:dd"
  type = "doorbell"
}
