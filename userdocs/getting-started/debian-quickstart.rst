=================
Debian Quickstart
=================

Deploying Warewulf for Debian 13 (trixie). Debian 12 (bookworm) is also
supported; package names and service names are unchanged between the two.

Install the basic services
==========================

.. code-block:: bash

   sudo apt install firewalld nfs-kernel-server tftpd-hpa isc-dhcp-server

.. note::

   ``isc-dhcp-server`` will fail to start until you tell it which interface
   to listen on. Edit ``/etc/default/isc-dhcp-server`` and set the
   ``INTERFACESv4=`` variable to your cluster's private network interface,
   for example::

      INTERFACESv4="enp2s0"

   Then ``sudo systemctl enable isc-dhcp-server``. (Running
   ``sudo dpkg-reconfigure isc-dhcp-server`` is an interactive shortcut for
   the same edit.)

Install Warewulf and dependencies
=================================

.. code-block:: bash

   sudo apt install build-essential curl unzip

   sudo apt install git golang nfs-common libgpgme-dev libassuan-dev

   mkdir ~/git
   cd ~/git
   git clone https://github.com/warewulf/warewulf.git
   cd warewulf
   git checkout main # or switch to a tag like 'v4.7.0'
   make all && sudo make install

Configure firewalld
===================

Restart firewalld to register the added service file, add the service
to the default zone, and reload.

.. note::

   This guide uses firewalld for consistency with the rest of Warewulf's
   documentation. If you use ``ufw`` or ``nftables`` directly instead, open
   ports for warewulf (TCP 9873), DHCP, NFS, and TFTP as appropriate.

.. code-block:: bash

   sudo systemctl restart firewalld
   sudo firewall-cmd --permanent --add-service warewulf
   sudo firewall-cmd --permanent --add-service dhcp
   sudo firewall-cmd --permanent --add-service nfs
   sudo firewall-cmd --permanent --add-service tftp
   sudo firewall-cmd --reload

Configure the controller
========================

Edit the file ``/etc/warewulf/warewulf.conf`` and ensure that you've
set the appropriate configuration parameters. Here are some of the
defaults for reference assuming that ``192.168.200.1`` is the IP
address of your cluster's private network interface:

.. note::

   The ``warewulf.conf`` shipped on Debian already sets the Debian-correct
   systemd unit names (``isc-dhcp-server``, ``tftpd-hpa``) and tftpd-hpa
   directory (``/srv/tftp``), so you don't need to override them here. The
   example below shows only the fields you typically *do* customize for
   your network.

.. code-block:: yaml

   ipaddr: 192.168.200.1
   netmask: 255.255.255.0
   network: 192.168.200.0
   warewulf:
     port: 9873
     secure: false
     update interval: 60
     autobuild overlays: true
     host overlay: true
   dhcp:
     enabled: true
     range start: 192.168.200.50
     range end: 192.168.200.99
   tftp:
     enabled: true
   nfs:
     enabled: true
     export paths:
     - path: /home
       export options: rw,sync
     - path: /opt
       export options: ro,sync,no_root_squash

.. note::

   The DHCP range ends at ``192.168.200.99`` and as you will see
   below, the first node static IP address (post boot) is configured
   to ``192.168.200.100``.

Start and enable the Warewulf service
=====================================

.. code-block:: bash

   # Start and enable the warewulfd service
   sudo systemctl enable --now warewulfd

Configure system services automatically
=======================================

There are a number of services and configurations that Warewulf relies
on to operate.  If you wish to configure all services, you can do so
with the following command. Running ``wwctl configure`` individually
(omitting the ``--all``) will print help and usage instructions.

.. code-block:: bash

   sudo wwctl configure --all

Verify TFTP iPXE binaries
=========================

``wwctl configure tftp`` (run as part of ``wwctl configure --all``
above) copies the iPXE binaries named in ``warewulf.conf`` from
``paths.ipxesource`` (``/usr/lib/ipxe`` on Debian) into the tftpd-hpa
root (``/srv/tftp/warewulf/``). Confirm both ends of the chain match:

.. code-block:: bash

   # Source binaries shipped by Debian's ipxe package
   ls /usr/lib/ipxe/ | grep -E 'undionly\.kpxe|snponly\.efi|ipxe-arm64\.efi'

   # Same files now served by tftpd-hpa
   ls /srv/tftp/warewulf/

If the source files are missing, ``apt install ipxe`` was skipped or
the package is too old. If ``/srv/tftp/warewulf/`` is empty, ``wwctl
configure tftp`` could not find the iPXE filenames named in
``warewulf.conf``. The default ``warewulf.conf`` on Debian uses
``undionly.kpxe`` (BIOS), ``snponly.efi`` (UEFI x86_64), and
``ipxe-arm64.efi`` (UEFI aarch64), all of which Debian ships in the
``ipxe`` package from ``trixie`` (1.21.1+) onward.

Pull and build the image
========================

This will pull a basic image from Docker Hub
and set it for the "default" node profile.

.. code-block:: bash

   sudo wwctl image import --build docker://ghcr.io/warewulf/warewulf-debian:12.0 debian-12.0
   sudo wwctl profile set default --image=debian-12.0

Set up the default node profile
===============================

Node configurations can be set via node profiles. Each node by default
is configured to be part of the ``default`` node profile, so any
changes you make to that profile will affect all nodes.

The following command will set the image we just imported above to
the ``default`` node profile:

.. code-block:: bash

   sudo wwctl profile set --yes --image debian-12.0 "default"


Next we set some default networking configurations for the first
ethernet device. On modern Linux distributions, the name of the device
is not critical, as it will be setup according to the HW
address. Because all nodes will share the netmask and gateway
configuration, we can set them in the default profile as follows:

.. code-block:: bash

   sudo wwctl profile set --yes --netdev eth0 --netmask 255.255.255.0 --gateway 192.168.200.1 "default"

Once those configurations have been set, you can view the changes by
listing the profiles as follows:

.. code-block:: bash

   sudo wwctl profile list -a

Add a node
==========

Adding nodes can be done while setting configurations in one
command. Here we are setting the IP address of ``eth0`` and setting
this node to be discoverable, which will then automatically have the
HW address added to the configuration as the node boots.

Node names must be unique. If you have node groups and/or multiple
clusters, designate them using dot notation.

Note that the full node configuration comes from both cascading
profiles and node configurations which always supersede profile
configurations.

.. code-block:: bash

   sudo wwctl node add n0000.cluster --ipaddr 192.168.200.100 --discoverable

At this point you can view the basic configuration of this node by
typing the following:

.. code-block:: bash

   sudo wwctl node list -a n0000.cluster

To make node changes effective, it is a good practice to update Warewulf
overlays with the following command:

.. code-block:: bash

   sudo wwctl overlay build

Now, turn on your compute node and watch it boot!
