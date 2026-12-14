# Services of your own, by name; the twelve a router comes with are left as
# the router has them while factory_services is unset.
resource "cr1000_services" "this" {
  services = {
    Pelican = {
      description = "Game server"
      ports = [
        { protocol = "tcp", source_ports = "45500-45599", destination_ports = "45500-45599" },
        { protocol = "udp", source_ports = "45500-45599", destination_ports = "45500-45599" },
      ]
    }
  }
}

# Or manage the factory services too: those not named are deleted.
resource "cr1000_services" "managed" {
  services = {}
  factory_services = {
    HTTPS = {
      description = "Secured Web Server"
      ports       = [{ protocol = "tcp", destination_ports = "443" }]
    }
    Ping = {
      description = "ICMP Echo Request"
      ports       = [{ protocol = "icmp", icmp_type = 8, icmp_code = 0 }]
    }
  }
}
