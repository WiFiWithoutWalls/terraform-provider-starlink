data "starlink_service_lines" "all" {}

output "active_service_lines" {
  value = [
    for line in data.starlink_service_lines.all.service_lines :
    line.service_line_number if line.active
  ]
}
