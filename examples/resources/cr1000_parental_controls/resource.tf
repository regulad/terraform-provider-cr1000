# No profiles: parental controls are off.
resource "cr1000_parental_controls" "this" {
  profiles = {}
}

# Or profiles, by name:
resource "cr1000_parental_controls" "bedtime" {
  profiles = {
    Bedtime = {
      internet = "off"
      devices  = ["aa:bb:cc:dd:ee:ff"]
      schedule = { days = ["Sun", "Mon", "Tue", "Wed", "Thu"], start = "21:00", end = "07:00" }
    }
  }
}
