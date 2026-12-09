resource "libvirt_pool" "portfolio" {
  name = "portfolio"
  type = "dir"
  target {
    path = var.pool_path
  }
}

resource "libvirt_network" "portfolio" {
  name      = "portfolio"
  mode      = "nat"
  domain    = "portfolio.lan"
  addresses = [var.network_cidr]
  autostart = true
  dhcp {
    enabled = false # IP fixes, posées par cloud-init
  }
  dns {
    enabled    = true
    local_only = true
    dynamic "hosts" {
      for_each = var.nodes
      content {
        hostname = hosts.key
        ip       = hosts.value.ip
      }
    }
  }
}

resource "libvirt_volume" "base" {
  name   = "debian-13-base.qcow2"
  pool   = libvirt_pool.portfolio.name
  source = var.image_url
  format = "qcow2"
}

resource "libvirt_volume" "root" {
  for_each       = var.nodes
  name           = "${each.key}-root.qcow2"
  pool           = libvirt_pool.portfolio.name
  base_volume_id = libvirt_volume.base.id
  size           = each.value.disk * 1024 * 1024 * 1024
  format         = "qcow2"
}

locals {
  gateway = cidrhost(var.network_cidr, 1)
  prefix  = split("/", var.network_cidr)[1]
}

resource "libvirt_cloudinit_disk" "init" {
  for_each = var.nodes
  name     = "${each.key}-cloudinit.iso"
  pool     = libvirt_pool.portfolio.name
  user_data = templatefile("${path.module}/cloud-init.yaml.tftpl", {
    hostname = each.key
    user     = var.ssh_user
    ssh_key  = var.ssh_public_key
  })
  network_config = templatefile("${path.module}/network.yaml.tftpl", {
    ip      = each.value.ip
    prefix  = local.prefix
    gateway = local.gateway
  })
}

resource "libvirt_domain" "node" {
  for_each   = var.nodes
  name       = "portfolio-${each.key}"
  vcpu       = each.value.vcpu
  memory     = each.value.memory
  autostart  = true
  qemu_agent = true
  cloudinit  = libvirt_cloudinit_disk.init[each.key].id

  cpu {
    mode = "host-passthrough"
  }

  network_interface {
    network_id = libvirt_network.portfolio.id
    addresses  = [each.value.ip]
    hostname   = each.key
  }

  # Disque en type « file » et non « volume » : avec un disque de type volume,
  # virt-aa-helper (AppArmor, Debian) n'ajoute pas l'image de base au profil
  # et qemu ne peut pas ouvrir la chaîne de backing (Permission denied).
  disk {
    file = libvirt_volume.root[each.key].id
    scsi = true
  }

  xml {
    xslt = file("${path.module}/disk-qcow2.xsl")
  }

  console {
    type        = "pty"
    target_type = "serial"
    target_port = "0"
  }

  lifecycle {
    ignore_changes = [cloudinit] # cloud-init ne sert qu'au premier boot
  }
}

# Inventaire Ansible généré : Terraform crée, Ansible configure.
resource "local_file" "inventory" {
  filename        = "${path.module}/../ansible/inventory/hosts.yml"
  file_permission = "0644"
  content = yamlencode({
    all = {
      vars = { ansible_user = var.ssh_user }
      children = {
        k3s = {
          hosts = { for name, n in var.nodes : name => { ansible_host = n.ip } }
        }
      }
    }
  })
}

output "nodes" {
  value = { for name, n in var.nodes : name => n.ip }
}
