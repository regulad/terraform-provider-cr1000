resource "cr1000_date_time" "this" {
  time_zone        = "eastern_time"
  automatic_update = true

  # The servers the page lists to edit; it hides, and this keeps, the
  # 0.north-america.pool.ntp.org and 1.north-america.pool.ntp.org around them.
  time_servers = ["cpe-ntpr.verizon.com", "cpe-ntpb.verizon.com", "cpe-ntpa.verizon.com"]
}
