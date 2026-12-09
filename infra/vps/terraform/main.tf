# VPS de sonde externe : il voit le site comme un visiteur, de l'extérieur de la maison.
# Aucun port entrant à part SSH depuis une seule IP ; tout le reste sort (sonde, remote write, alertes).

resource "openstack_compute_keypair_v2" "probe" {
  name       = var.name
  public_key = var.ssh_public_key
}

resource "openstack_networking_secgroup_v2" "probe" {
  name                 = var.name
  description          = "Sonde portfolio : SSH depuis une seule IP"
  delete_default_rules = true
}

resource "openstack_networking_secgroup_rule_v2" "ssh" {
  security_group_id = openstack_networking_secgroup_v2.probe.id
  direction         = "ingress"
  ethertype         = "IPv4"
  protocol          = "tcp"
  port_range_min    = 22
  port_range_max    = 22
  remote_ip_prefix  = var.ssh_allowed_cidr
}

resource "openstack_networking_secgroup_rule_v2" "egress_v4" {
  security_group_id = openstack_networking_secgroup_v2.probe.id
  direction         = "egress"
  ethertype         = "IPv4"
}

resource "openstack_networking_secgroup_rule_v2" "egress_v6" {
  security_group_id = openstack_networking_secgroup_v2.probe.id
  direction         = "egress"
  ethertype         = "IPv6"
}

resource "openstack_compute_instance_v2" "probe" {
  name            = var.name
  flavor_name     = var.flavor
  image_name      = var.image
  key_pair        = openstack_compute_keypair_v2.probe.name
  security_groups = [openstack_networking_secgroup_v2.probe.name]

  network {
    name = var.external_network
  }

  # cloud-init installe Docker et récupère infra/vps ; les secrets (.env) sont posés
  # ensuite par SSH, jamais dans les user-data (lisibles via l'API de métadonnées).
  user_data = templatefile("${path.module}/cloud-init.yaml.tftpl", {
    repo_url = var.repo_url
    domain   = var.domain
  })

  lifecycle {
    ignore_changes = [user_data, image_name]
  }
}

output "ipv4" {
  value = openstack_compute_instance_v2.probe.access_ip_v4
}
