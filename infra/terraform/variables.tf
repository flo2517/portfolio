variable "libvirt_uri" {
  type    = string
  default = "qemu:///system"
}

variable "pool_path" {
  description = "Dossier du pool libvirt. SUPPOSITION : zpool1 est monté sur /zpool1 (la racine md0 est presque pleine)."
  type        = string
  default     = "/zpool1/libvirt/portfolio"
}

variable "image_url" {
  description = "Image cloud Debian 13 (trixie)."
  type        = string
  default     = "https://cloud.debian.org/images/cloud/trixie/latest/debian-13-genericcloud-amd64.qcow2"
}

variable "network_cidr" {
  description = "Réseau NAT des VM. Évite 10.42/16 et 10.43/16, utilisés par k3s pour les pods et services."
  type        = string
  default     = "192.168.150.0/24"
}

variable "nodes" {
  description = "Les 3 nœuds k3s (tous control-plane, etcd embarqué)."
  type = map(object({
    ip     = string
    vcpu   = number
    memory = number # Mio
    disk   = number # Go
  }))
  default = {
    "k3s-1" = { ip = "192.168.150.11", vcpu = 4, memory = 8192, disk = 40 }
    "k3s-2" = { ip = "192.168.150.12", vcpu = 4, memory = 8192, disk = 40 }
    "k3s-3" = { ip = "192.168.150.13", vcpu = 4, memory = 8192, disk = 40 }
  }
}

variable "ssh_user" {
  type    = string
  default = "florian"
}

variable "ssh_public_key" {
  description = "Clé publique SSH injectée par cloud-init."
  type        = string
}
