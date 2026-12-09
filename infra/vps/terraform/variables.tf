variable "name" {
  type    = string
  default = "portfolio-probe"
}

variable "flavor" {
  description = "OVHcloud : d2-2 (1 vCPU, 2 Go) suffit pour blackbox + vmagent + Gatus."
  type        = string
  default     = "d2-2"
}

variable "image" {
  type    = string
  default = "Debian 13"
}

variable "external_network" {
  description = "Réseau public de la région (Ext-Net chez OVHcloud)."
  type        = string
  default     = "Ext-Net"
}

variable "ssh_public_key" {
  type = string
}

variable "ssh_allowed_cidr" {
  description = "Seule source autorisée en SSH (ton IP publique en /32)."
  type        = string
}

variable "domain" {
  type    = string
  default = "thrallweb.fr"
}

variable "repo_url" {
  type    = string
  default = "https://github.com/flo2517/portfolio.git"
}
