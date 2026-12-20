/*
 * The sample infrastructure the interface shows in demo mode: a small
 * company's two Proxmox VE clusters, a Kubernetes cluster on guests of the
 * first, a backup server, a file server and a server not yet installed. Every
 * name is invented. Times are counted back from when the page loads, so the
 * data always reads as fresh.
 */
import type { components } from "../api/schema";

export type S = components["schemas"];

const loaded = Date.now();
const minute = 60_000;

/** A time minutes before the page loaded. */
export function ago(minutes: number): string {
  return new Date(loaded - minutes * minute).toISOString();
}
/** A time days before the page loaded. */
export const daysAgo = (days: number) => ago(days * 24 * 60);
/** A time minutes after the page loaded. */
export const ahead = (minutes: number) => ago(-minutes);
/** A date, without its time, days after the page loaded. */
export const dateAhead = (days: number) => daysAgo(-days).slice(0, 10);

export const MiB = 2 ** 20;
export const GiB = 2 ** 30;
export const TiB = 2 ** 40;
export const GB = 1e9;

export const sam: S["Person"] = { id: 1, name: "Sam Rivera" };
export const jordan: S["Person"] = { id: 2, name: "Jordan Lee" };
export const priya: S["Person"] = { id: 3, name: "Priya Nair" };

const uuid = (n: number) =>
  `4c4c4544-0051-4d10-8000-${String(n).padStart(12, "0")}`;
const fingerprint = (seed: string) =>
  `SHA256:${btoa(seed.repeat(8)).replaceAll("=", "").slice(0, 43)}`;
const mac = (n: number) =>
  `52:54:00:${["1a", "2b", "3c"][n % 3] ?? "4d"}:${String(n).padStart(2, "0")}:${String((n * 7) % 100).padStart(2, "0")}`;

// The people's own keys, as machines list them.
const samKey = fingerprint("sam");
const jordanKey = fingerprint("jordan");
const lanvoyKey = fingerprint("lanvoy");

/** The subnets of the address plan, by id. */
export const subnetIds = { servers: 1, management: 2, cluster: 3, lab: 4 };

function localUsers(extra: S["LocalUser"][] = []): S["LocalUser"][] {
  return [
    {
      name: "lanvoy",
      comment: "Lanvoy",
      lanvoy: true,
      expired: false,
      keys: [lanvoyKey],
      local: false,
    },
    {
      name: "sam",
      comment: sam.name,
      lanvoy: true,
      expired: false,
      keys: [samKey],
      local: false,
    },
    {
      name: "jordan",
      comment: jordan.name,
      lanvoy: true,
      expired: false,
      keys: [jordanKey],
      local: false,
    },
    ...extra,
  ];
}

function settings(lab = false): S["Settings"] {
  return {
    resolvers: ["10.10.0.53"],
    lanvoyResolvers: ["10.10.0.53"],
    timeDaemon: "chrony",
    timeServers: [lab ? "10.40.0.1" : "10.10.0.1"],
    lanvoyTimeServers: ["10.10.0.1"],
    console: "ttyS0",
    consoleOn: true,
    consoleByLanvoy: true,
    consoleBoot: "console=tty0 console=ttyS0,115200",
  };
}

function service(
  unit: string,
  description: string,
  state: S["SystemService"]["state"] = "running",
  result = "success",
): S["SystemService"] {
  return {
    unit,
    description,
    state,
    atBoot: "enabled",
    daemon: true,
    restartable: unit !== "ssh.service",
    result,
  };
}

const baseServices = [
  service("ssh.service", "OpenBSD Secure Shell server"),
  service("chrony.service", "chrony, an NTP client/server"),
  service("cron.service", "Regular background program processing daemon"),
];

const pveServices = [
  service("pve-cluster.service", "The Proxmox VE cluster filesystem"),
  service("corosync.service", "Corosync Cluster Engine"),
  service("pvedaemon.service", "PVE API Daemon"),
  service("pveproxy.service", "PVE API Proxy Server"),
  service("pve-ha-lrm.service", "PVE Local HA Resource Manager Daemon"),
  service("zfs-zed.service", "ZFS Event Daemon (zed)"),
  ...baseServices,
];

function pending(security: number, other: number): S["MachineUpdates"] {
  const names = [
    ["libssl3t64", "3.5.4-1~deb13u1", "3.5.4-1~deb13u2"],
    ["openssl", "3.5.4-1~deb13u1", "3.5.4-1~deb13u2"],
    ["libc6", "2.41-12", "2.41-12+deb13u1"],
    ["libc-bin", "2.41-12", "2.41-12+deb13u1"],
    ["dbus", "1.16.2-2", "1.16.2-2+deb13u1"],
    ["passwd", "1:4.17.4-2", "1:4.17.4-2+deb13u1"],
    ["curl", "8.14.1-2", "8.14.1-2+deb13u1"],
    ["tzdata", "2025b-4", "2025c-0+deb13u1"],
    ["vim-tiny", "2:9.1.1230-2", "2:9.1.1230-2+deb13u1"],
    ["rsync", "3.4.1+ds1-5", "3.4.1+ds1-5+deb13u1"],
    ["less", "668-1", "668-1+deb13u1"],
    ["git", "1:2.47.3-0+deb13u1", "1:2.47.3-0+deb13u2"],
  ];
  const list = names.slice(0, security + other).map(([name, from, to], i) => ({
    name: name ?? "",
    from: from ?? "",
    to: to ?? "",
    security: i < security,
    official: true,
  }));
  return {
    pending: list,
    securityCount: security,
    restartNeeded: security > 2,
    updatesItself: false,
    workedOut: true,
    workedOutAt: ago(40),
    error: "",
  };
}

function hostNetwork(
  n: number,
  address: string,
  vlan30: string,
): S["MachineNetwork"] {
  return {
    tool: "ifupdown2",
    interfaces: [
      {
        name: "eno1",
        kind: "ethernet",
        mac: mac(n),
        up: true,
        carrier: true,
        master: "bond0",
        parent: "",
        vlanId: 0,
        addresses: [],
        switch: "sw-core port 1/" + String(n * 2 - 1),
      },
      {
        name: "eno2",
        kind: "ethernet",
        mac: mac(n + 40),
        up: true,
        carrier: true,
        master: "bond0",
        parent: "",
        vlanId: 0,
        addresses: [],
        switch: "sw-core port 1/" + String(n * 2),
      },
      {
        name: "bond0",
        kind: "bond",
        mac: mac(n),
        up: true,
        carrier: true,
        master: "vmbr0",
        parent: "",
        vlanId: 0,
        addresses: [],
        switch: "",
      },
      {
        name: "vmbr0",
        kind: "bridge",
        mac: mac(n),
        up: true,
        carrier: true,
        master: "",
        parent: "",
        vlanId: 0,
        addresses: [`${address}/24`],
        switch: "",
      },
      {
        name: "vmbr0.30",
        kind: "vlan",
        mac: mac(n),
        up: true,
        carrier: true,
        master: "",
        parent: "vmbr0",
        vlanId: 30,
        addresses: [`${vlan30}/24`],
        switch: "",
      },
    ],
    routes: [
      {
        destination: "default",
        gateway: address.replace(/\.\d+$/, ".1"),
        interface: "vmbr0",
        protocol: "static",
      },
    ],
    neighbors: [
      {
        address: address.replace(/\.\d+$/, ".1"),
        mac: "02:00:5e:10:00:01",
        interface: "vmbr0",
        state: "REACHABLE",
      },
    ],
  };
}

function guestNetwork(n: number, address: string): S["MachineNetwork"] {
  return {
    tool: "ifupdown",
    interfaces: [
      {
        name: "ens18",
        kind: "ethernet",
        mac: mac(n),
        up: true,
        carrier: true,
        master: "",
        parent: "",
        vlanId: 0,
        addresses: [`${address}/24`],
        switch: "",
      },
    ],
    routes: [
      {
        destination: "default",
        gateway: address.replace(/\.\d+$/, ".1"),
        interface: "ens18",
        protocol: "static",
      },
    ],
    neighbors: [],
  };
}

function hardware(
  model: string,
  cores: number,
  memoryGiB: number,
  disks: [string, number, string][],
  cards: number,
  n: number,
): S["Hardware"] {
  return {
    manufacturer: "Sample Systems",
    model,
    processors: [
      {
        name: "CPU 1",
        model: `x86-64, ${String(cores)} cores at 2.6 GHz`,
        cores,
        threads: cores * 2,
        health: "OK",
      },
    ],
    memoryGiB,
    memory: Array.from({ length: memoryGiB / 32 }, (_, i) => ({
      name: `DIMM ${String.fromCharCode(65 + (i % 8))}${String(Math.floor(i / 8) + 1)}`,
      capacityMiB: 32 * 1024,
      type: "DDR5",
      health: "OK",
    })),
    disks: disks.map(([name, gb, media], i) => ({
      name,
      model: media === "SSD" ? `NV-${String(gb)} NVMe` : `HD-${String(gb)} SAS`,
      serialNumber: `S${String(n)}D${String(i)}X${String(4400 + n * 13 + i)}`,
      capacityBytes: gb * GB,
      media,
      health: "OK",
    })),
    networkCards: Array.from({ length: cards }, (_, i) => ({
      name: `NIC.Embedded.${String(i + 1)}`,
      mac: mac(n + i * 40),
      speedMbps: 10000,
      link: "Up",
      health: "OK",
    })),
    firmware: [
      { name: "BIOS", version: "2.6.1" },
      { name: "Management controller", version: "7.10.30" },
    ],
    sensors: [
      {
        kind: "temperature",
        name: "CPU 1",
        reading: `${String(48 + (n % 5))} °C`,
        health: "OK",
      },
      { kind: "temperature", name: "Inlet", reading: "22 °C", health: "OK" },
      {
        kind: "fan",
        name: "Fan 1",
        reading: `${String(5400 + n * 60)} RPM`,
        health: "OK",
      },
      {
        kind: "power supply",
        name: "PSU 1",
        reading: `${String(210 + n * 9)} W`,
        health: "OK",
      },
      {
        kind: "power supply",
        name: "PSU 2",
        reading: `${String(205 + n * 9)} W`,
        health: "OK",
      },
    ],
  };
}

function managementInterface(
  n: number,
  address: string,
  protocol: "redfish" | "ipmi",
  hw: S["Hardware"],
  power = "On",
): S["ManagementInterface"] {
  return {
    protocol,
    address,
    certificate: protocol === "redfish" ? fingerprint(`bmc${String(n)}`) : "",
    uuid: uuid(n),
    serialNumber: `AS7P${String(n).padStart(3, "0")}`,
    connectedAt: daysAgo(120),
    readAt: ago(1),
    power,
    health: "OK",
    reachable: true,
    missedReads: 0,
    readError: "",
    hardware: hw,
    hardwareReadAt: ago(55),
    hardwareError: "",
    console: {
      address: protocol === "redfish" ? `https://${address}/console` : "",
      note:
        protocol === "redfish"
          ? ""
          : "the interface's serial console is reached over IPMI",
    },
    virtualMedia: protocol === "redfish",
  };
}

type Base = Pick<S["Machine"], "id" | "hostName" | "address"> &
  Partial<S["Machine"]>;

function machine(m: Base): S["Machine"] {
  return {
    systemUuid: uuid(m.id),
    serialNumber: "",
    state: "built",
    connectedAt: daysAgo(90),
    osReached: true,
    readAt: ago(1),
    distribution: "debian",
    version: "13",
    kernel: "6.12.57+deb13-amd64",
    startedAt: daysAgo(12),
    timeZone: "Etc/UTC",
    products: [],
    approvalForEveryChange: false,
    localUsers: localUsers(),
    settings: settings(),
    packages: {
      chosen: [
        { name: "htop", origin: "official" },
        { name: "tmux", origin: "official" },
      ],
      proxmox: [],
    },
    updates: pending(0, 0),
    services: { state: "running", units: baseServices },
    reachable: true,
    missedReads: 0,
    readError: "",
    maker: "",
    model: "",
    virtualization: "",
    physical: false,
    ...m,
  };
}

function guestDisks(entries: [string, string, number][]): S["GuestDisk"][] {
  return entries.map(([name, storage, sizeGiB], i) => ({
    name,
    storage,
    volume: `${storage}:vm-disk-${String(i)}`,
    size: sizeGiB * GiB,
  }));
}

function guest(
  kind: "qemu" | "lxc",
  id: number,
  name: string,
  node: string,
  cpus: number,
  memoryGiB: number,
  disks: [string, string, number][],
  address: string,
  n: number,
  more: Partial<S["Guest"]> = {},
): S["Guest"] {
  return {
    kind,
    id,
    name,
    node,
    state: "running",
    template: false,
    cpus,
    memory: memoryGiB * GiB,
    disks: guestDisks(disks),
    cards: [
      {
        name: kind === "lxc" ? "eth0" : "net0",
        mac: mac(n),
        bridge: "vmbr0",
      },
    ],
    snapshots: [],
    interfaces: [
      {
        name: kind === "lxc" ? "eth0" : "ens18",
        mac: mac(n),
        addresses: address ? [address] : [],
      },
    ],
    readAt: ago(1),
    ...more,
  };
}

const core = { id: 1, name: "core" };
const lab = { id: 2, name: "test" };

function member(
  cluster: { id: number; name: string },
  name: string,
): S["MachineCluster"] {
  return { ...cluster, member: name, majority: true };
}

function onCluster(
  cluster: { id: number; name: string },
  g: S["Guest"],
  host: number,
): S["MachineCluster"] {
  return { ...cluster, guest: g, host, majority: true };
}

function pveHost(
  id: number,
  hostName: string,
  address: string,
  bmc: string,
  cluster: { id: number; name: string },
  more: Partial<S["Machine"]> = {},
): S["Machine"] {
  const hw = hardware(
    cluster.id === 1 ? "AS-2240" : "AS-1120",
    cluster.id === 1 ? 32 : 16,
    cluster.id === 1 ? 256 : 128,
    cluster.id === 1
      ? [
          ["Disk.Bay.0", 960, "SSD"],
          ["Disk.Bay.1", 960, "SSD"],
          ...(hostName === "pve3"
            ? ([
                ["Disk.Bay.2", 4000, "HDD"],
                ["Disk.Bay.3", 4000, "HDD"],
                ["Disk.Bay.4", 4000, "HDD"],
              ] as [string, number, string][])
            : []),
        ]
      : [["Disk.Bay.0", 1920, "SSD"]],
    2,
    id,
  );
  return machine({
    id,
    hostName,
    address,
    serialNumber: `AS7P${String(id).padStart(3, "0")}`,
    kernel: "6.17.2-1-pve",
    products: [{ name: "Proxmox VE", version: "9.1.2" }],
    managementInterface: managementInterface(
      id,
      bmc,
      cluster.id === 1 ? "redfish" : "ipmi",
      hw,
    ),
    systemHardware: hw,
    maker: hw.manufacturer,
    model: hw.model,
    physical: true,
    asset: id,
    settings: settings(cluster.id === 2),
    packages: {
      chosen: [{ name: "htop", origin: "official" }],
      proxmox: ["proxmox-ve", "zfsutils-linux", "ceph-common"],
    },
    network: hostNetwork(id, address, address.replace(/^10\.\d+\./, "10.30.")),
    services: { state: "running", units: pveServices },
    cluster: member(cluster, hostName),
    ...more,
  });
}

export function machines(): S["Machine"][] {
  const web1 = guest(
    "qemu",
    101,
    "web-1",
    "pve1",
    4,
    8,
    [["scsi0", "local-zfs", 40]],
    "10.10.0.31",
    7,
  );
  const db1 = guest(
    "qemu",
    102,
    "db-1",
    "pve2",
    8,
    32,
    [
      ["scsi0", "local-zfs", 40],
      ["scsi1", "local-zfs", 400],
    ],
    "10.10.0.32",
    8,
    {
      snapshots: [
        {
          name: "before-upgrade",
          taken: daysAgo(9),
          description: "Before PostgreSQL 17.6",
        },
      ],
    },
  );
  const k8s = (n: number, node: string) =>
    guest(
      "qemu",
      110 + n,
      `k8s-${String(n)}`,
      node,
      8,
      32,
      [["scsi0", "local-zfs", 120]],
      `10.10.0.4${String(n)}`,
      8 + n,
    );
  const dns1 = guest(
    "lxc",
    201,
    "dns-1",
    "pve3",
    2,
    1,
    [["rootfs", "local-zfs", 8]],
    "10.10.0.53",
    12,
  );
  const ci1 = guest(
    "qemu",
    301,
    "ci-1",
    "test1",
    8,
    16,
    [["scsi0", "local-lvm", 200]],
    "10.40.0.31",
    13,
  );
  const staging = guest(
    "qemu",
    302,
    "staging-web",
    "test2",
    4,
    8,
    [["scsi0", "local-lvm", 60]],
    "",
    14,
    {
      state: "stopped",
      addressesNote: "it is stopped, so its agent cannot say",
    },
  );
  const backupHw = hardware(
    "AS-2360",
    16,
    128,
    [
      ["Disk.Bay.0", 480, "SSD"],
      ["Disk.Bay.1", 480, "SSD"],
      ...Array.from(
        { length: 8 },
        (_, i) =>
          [`Disk.Bay.${String(i + 2)}`, 4000, "HDD"] as [
            string,
            number,
            string,
          ],
      ),
    ],
    2,
    15,
  );
  const newHw = hardware(
    "AS-2240",
    32,
    256,
    [
      ["Disk.Bay.0", 960, "SSD"],
      ["Disk.Bay.1", 960, "SSD"],
    ],
    2,
    17,
  );

  return [
    pveHost(1, "pve1", "10.10.0.11", "10.20.0.11", core, {
      updates: pending(4, 8),
    }),
    pveHost(2, "pve2", "10.10.0.12", "10.20.0.12", core),
    pveHost(3, "pve3", "10.10.0.13", "10.20.0.13", core),
    pveHost(4, "test1", "10.40.0.11", "10.20.0.21", lab, {
      updates: pending(1, 3),
    }),
    pveHost(5, "test2", "10.40.0.12", "10.20.0.22", lab),
    pveHost(6, "test3", "10.40.0.13", "10.20.0.23", lab, {
      reachable: false,
      missedReads: 31,
      readAt: ago(32),
      readError: "dial tcp 10.40.0.13:22: connect: no route to host",
      cluster: { ...member(lab, "test3") },
    }),
    machine({
      id: 7,
      hostName: "web-1",
      address: "10.10.0.31",
      virtualization: "kvm",
      network: guestNetwork(7, "10.10.0.31"),
      services: {
        state: "running",
        units: [
          service("docker.service", "Docker Application Container Engine"),
          ...baseServices,
        ],
      },
      docker: {
        state: "running",
        version: "28.5.2",
        stacks: [
          {
            project: "shop",
            folder: "/srv/shop",
            state: "running",
            restartable: true,
            containers: [
              container("shop-proxy-1", "caddy:2.10", "proxy", ago(60 * 26)),
              container(
                "shop-app-1",
                "registry.corp.example/shop/app:4.12.0",
                "app",
                ago(60 * 26),
              ),
              container(
                "shop-cache-1",
                "valkey/valkey:8.1",
                "cache",
                ago(60 * 26),
              ),
            ],
          },
        ],
        containers: [
          container(
            "node-exporter",
            "prom/node-exporter:v1.9.1",
            "",
            daysAgo(12),
          ),
        ],
      },
      cluster: onCluster(core, web1, 1),
    }),
    machine({
      id: 8,
      hostName: "db-1",
      address: "10.10.0.32",
      virtualization: "kvm",
      approvalForEveryChange: true,
      network: guestNetwork(8, "10.10.0.32"),
      services: {
        state: "running",
        units: [
          service("postgresql@17-main.service", "PostgreSQL Cluster 17-main"),
          ...baseServices,
        ],
      },
      updates: pending(2, 1),
      cluster: onCluster(core, db1, 2),
    }),
    ...[1, 2, 3].map((n) =>
      machine({
        id: 8 + n,
        hostName: `k8s-${String(n)}`,
        address: `10.10.0.4${String(n)}`,
        virtualization: "kvm",
        network: guestNetwork(8 + n, `10.10.0.4${String(n)}`),
        services: {
          state: "running",
          units: [
            service("kubelet.service", "kubelet: The Kubernetes Node Agent"),
            service("containerd.service", "containerd container runtime"),
            ...baseServices,
          ],
        },
        kubernetesNode: {
          cluster: 1,
          clusterName: "apps",
          node: `k8s-${String(n)}`,
        },
        cluster: onCluster(core, k8s(n, `pve${String(n)}`), n),
      }),
    ),
    machine({
      id: 12,
      hostName: "dns-1",
      address: "10.10.0.53",
      virtualization: "lxc",
      kernel: "6.17.2-1-pve",
      network: guestNetwork(12, "10.10.0.53"),
      services: {
        state: "running",
        units: [
          service("unbound.service", "Unbound DNS server"),
          ...baseServices,
        ],
      },
      cluster: onCluster(core, dns1, 3),
    }),
    machine({
      id: 13,
      hostName: "ci-1",
      address: "",
      state: "observed",
      osReached: false,
      readAt: undefined,
      distribution: "",
      version: "",
      kernel: "",
      startedAt: undefined,
      timeZone: "",
      localUsers: [],
      settings: undefined,
      packages: undefined,
      updates: undefined,
      services: undefined,
      virtualization: "kvm",
      cluster: onCluster(lab, ci1, 4),
    }),
    machine({
      id: 14,
      hostName: "staging-web",
      address: "",
      state: "observed",
      osReached: false,
      readAt: undefined,
      distribution: "",
      version: "",
      kernel: "",
      startedAt: undefined,
      timeZone: "",
      localUsers: [],
      settings: undefined,
      packages: undefined,
      updates: undefined,
      services: undefined,
      virtualization: "kvm",
      cluster: onCluster(lab, staging, 5),
    }),
    machine({
      id: 15,
      hostName: "backup-1",
      address: "10.10.0.20",
      serialNumber: "AS7P015",
      kernel: "6.17.2-1-pve",
      products: [{ name: "Proxmox Backup Server", version: "4.1.0" }],
      managementInterface: managementInterface(
        15,
        "10.20.0.20",
        "redfish",
        backupHw,
      ),
      systemHardware: backupHw,
      maker: backupHw.manufacturer,
      model: backupHw.model,
      physical: true,
      asset: 7,
      network: guestNetwork(15, "10.10.0.20"),
      services: {
        state: "running",
        units: [
          service("proxmox-backup.service", "Proxmox Backup API Server"),
          service(
            "proxmox-backup-proxy.service",
            "Proxmox Backup API Proxy Server",
          ),
          ...baseServices,
        ],
      },
    }),
    machine({
      id: 16,
      hostName: "files-1",
      address: "10.10.0.25",
      serialNumber: "TW-22841",
      maker: "Sample Desktops",
      model: "Tower 7",
      physical: true,
      asset: 8,
      timeZone: "Europe/Berlin",
      network: guestNetwork(16, "10.10.0.25"),
      updates: pending(0, 5),
      services: {
        state: "running",
        units: [
          service(
            "backup-sync.service",
            "Copy the shares to the backup server",
            "failed",
            "exit-code",
          ),
          service("docker.service", "Docker Application Container Engine"),
          service("smbd.service", "Samba SMB Daemon"),
          ...baseServices,
        ],
      },
      docker: {
        state: "running",
        version: "28.5.2",
        stacks: [
          {
            project: "wiki",
            folder: "/srv/wiki",
            state: "partly running",
            restartable: true,
            containers: [
              container("wiki-db-1", "postgres:17", "db", daysAgo(4)),
              {
                ...container(
                  "wiki-search-1",
                  "opensearch:2.19",
                  "search",
                  ago(25),
                ),
                state: "restarting",
                exitCode: 137,
                restartCount: 14,
                attention: true,
              },
              container("wiki-app-1", "wiki/app:3.4", "app", daysAgo(4)),
            ],
          },
        ],
        containers: [],
      },
    }),
    machine({
      id: 17,
      hostName: "AS7Q2K9",
      address: "",
      serialNumber: "AS7Q2K9",
      state: "observed",
      osReached: false,
      readAt: undefined,
      connectedAt: daysAgo(2),
      distribution: "",
      version: "",
      kernel: "",
      startedAt: undefined,
      timeZone: "",
      localUsers: [],
      settings: undefined,
      packages: undefined,
      updates: undefined,
      services: undefined,
      maker: newHw.manufacturer,
      model: newHw.model,
      physical: true,
      asset: 9,
      managementInterface: managementInterface(
        17,
        "10.20.0.30",
        "redfish",
        newHw,
        "Off",
      ),
      inspection: {
        inspectedAt: daysAgo(1),
        uuid: uuid(17),
        serialNumber: "AS7Q2K9",
        manufacturer: newHw.manufacturer,
        model: newHw.model,
        reached: "10.10.0.60",
        networkCards: [
          { name: "eno1", mac: mac(17) },
          { name: "eno2", mac: mac(57) },
        ],
        disks: [
          {
            name: "nvme0n1",
            model: "NV-960 NVMe",
            serialNumber: "S17D0X4621",
            sizeBytes: 960 * GB,
            kind: "NVMe",
            transport: "nvme",
            empty: true,
          },
          {
            name: "nvme1n1",
            model: "NV-960 NVMe",
            serialNumber: "S17D1X4622",
            sizeBytes: 960 * GB,
            kind: "NVMe",
            transport: "nvme",
            empty: true,
          },
        ],
      },
    }),
  ];
}

function container(
  name: string,
  image: string,
  serviceName: string,
  since: string,
): S["DockerContainer"] {
  return {
    name,
    image,
    imageId: `sha256:${name.length.toString(16).padStart(4, "0")}c0ffee${String(image.length)}`,
    state: "running",
    exitCode: 0,
    health: serviceName === "app" ? "healthy" : "",
    since,
    restartCount: 0,
    restartPolicy: "unless-stopped",
    service: serviceName,
    attention: false,
    restartable: true,
  };
}

function storageOn(
  members: string[],
  size: number,
  used: number,
  down: string[] = [],
): S["StorageOnMember"][] {
  return members.map((m) => ({
    member: m,
    state: down.includes(m) ? "unknown" : "available",
    size,
    used,
  }));
}

function zpool(
  member: string,
  name: string,
  health: string,
  size: number,
  used: number,
  disks: S["PoolDisk"][],
  storage: string[],
  guests: S["StorageGuest"][],
): S["ClusterPool"] {
  return {
    member,
    name,
    health,
    size,
    used,
    free: size - used,
    errors: "No known data errors",
    scan: "scrub repaired 0B in 00:41:12 with 0 errors",
    lastCheck: {
      kind: "scrub",
      inProgress: false,
      canceled: false,
      at: daysAgo(6),
      repaired: "0B",
      errors: 0,
    },
    disks,
    storage,
    guests,
    readAt: ago(2),
  };
}

const disk = (
  name: string,
  group: string,
  state = "ONLINE",
): S["PoolDisk"] => ({
  name,
  group,
  state,
  read: 0,
  write: 0,
  checksum: 0,
});

export function clusters(): S["Cluster"][] {
  const coreMember = (
    n: number,
    cpuUsed: number,
    memUsed: number,
  ): S["ClusterMember"] => ({
    name: `pve${String(n)}`,
    address: `10.10.0.1${String(n)}`,
    online: true,
    cpus: 64,
    cpuUsed,
    memory: 256 * GiB,
    memoryUsed: memUsed * GiB,
    disk: 860 * GiB,
    diskUsed: 21 * GiB,
    machine: n,
  });
  const labMember = (
    n: number,
    online: boolean,
    cpuUsed: number,
    memUsed: number,
  ): S["ClusterMember"] => ({
    name: `test${String(n)}`,
    address: `10.40.0.1${String(n)}`,
    online,
    cpus: 32,
    cpuUsed,
    memory: 128 * GiB,
    memoryUsed: memUsed * GiB,
    disk: 94 * GiB,
    diskUsed: 9 * GiB,
    machine: 3 + n,
  });
  const g = (
    machine: number,
    name: string,
    node: string,
  ): S["StorageGuest"] => ({
    machine,
    name,
    node,
  });
  const coreGuests = [
    g(7, "web-1", "pve1"),
    g(9, "k8s-1", "pve1"),
    g(8, "db-1", "pve2"),
    g(10, "k8s-2", "pve2"),
    g(11, "k8s-3", "pve3"),
    g(12, "dns-1", "pve3"),
  ];
  return [
    {
      id: 1,
      platformId: "core-7f3a9c",
      name: "core",
      connectedAt: daysAgo(120),
      readAt: ago(1),
      reachable: true,
      missedReads: 0,
      readError: "",
      clusterSubnet: subnetIds.cluster,
      status: {
        standalone: false,
        majority: true,
        version: "9.1.2",
        members: [
          coreMember(1, 0.18, 61),
          coreMember(2, 0.34, 112),
          coreMember(3, 0.12, 49),
        ],
        storage: [
          {
            name: "local",
            type: "dir",
            backing: "/var/lib/vz",
            shared: false,
            disabled: false,
            content: ["iso", "vztmpl", "backup"],
            members: storageOn(["pve1", "pve2", "pve3"], 94 * GiB, 18 * GiB),
            guests: [],
          },
          {
            name: "local-zfs",
            type: "zfspool",
            backing: "rpool/data",
            shared: false,
            disabled: false,
            content: ["images", "rootdir"],
            members: storageOn(["pve1", "pve2", "pve3"], 840 * GiB, 310 * GiB),
            guests: coreGuests,
          },
          {
            name: "tank",
            type: "zfspool",
            backing: "tank",
            shared: false,
            disabled: false,
            content: ["images"],
            members: storageOn(["pve3"], 7.2 * TiB, 2.9 * TiB),
            guests: [],
          },
          {
            name: "backup-1",
            type: "pbs",
            backing: "backup-1:main",
            shared: true,
            disabled: false,
            content: ["backup"],
            members: storageOn(["pve1", "pve2", "pve3"], 29 * TiB, 6.4 * TiB),
            guests: [],
          },
        ],
        pools: [
          ...[1, 2, 3].map((n) =>
            zpool(
              `pve${String(n)}`,
              "rpool",
              "ONLINE",
              894 * GiB,
              (180 + n * 40) * GiB,
              [disk("nvme0n1p3", "mirror-0"), disk("nvme1n1p3", "mirror-0")],
              ["local", "local-zfs"],
              coreGuests.filter((x) => x.node === `pve${String(n)}`),
            ),
          ),
          {
            ...zpool(
              "pve3",
              "tank",
              "DEGRADED",
              10.9 * TiB,
              2.9 * TiB,
              [
                disk("sda", "raidz1-0"),
                disk("sdb", "raidz1-0"),
                {
                  ...disk("sdc", "raidz1-0", "FAULTED"),
                  write: 23,
                  message: "too many errors",
                },
              ],
              ["tank"],
              [],
            ),
            status:
              "One or more devices are faulted in response to persistent errors. Sufficient replicas exist for the pool to continue functioning in a degraded state.",
            action:
              "Replace the faulted device, or use 'zpool clear' to mark the device repaired.",
          },
        ],
        volumeGroups: [],
        thinPools: [],
        storageReads: ["pve1", "pve2", "pve3"].map((m) => ({
          member: m,
          readAt: ago(2),
        })),
      },
    },
    {
      id: 2,
      platformId: "test-41d0e2",
      name: "test",
      connectedAt: daysAgo(45),
      readAt: ago(1),
      reachable: true,
      missedReads: 0,
      readError: "",
      clusterSubnet: subnetIds.lab,
      status: {
        standalone: false,
        majority: true,
        version: "9.1.2",
        members: [
          labMember(1, true, 0.41, 22),
          labMember(2, true, 0.02, 6),
          labMember(3, false, 0, 0),
        ],
        storage: [
          {
            name: "local",
            type: "dir",
            backing: "/var/lib/vz",
            shared: false,
            disabled: false,
            content: ["iso", "vztmpl", "backup"],
            members: storageOn(
              ["test1", "test2", "test3"],
              94 * GiB,
              12 * GiB,
              ["test3"],
            ),
            guests: [],
          },
          {
            name: "local-lvm",
            type: "lvmthin",
            backing: "pve/data",
            shared: false,
            disabled: false,
            content: ["images", "rootdir"],
            members: storageOn(
              ["test1", "test2", "test3"],
              1.6 * TiB,
              260 * GiB,
              ["test3"],
            ),
            guests: [g(13, "ci-1", "test1"), g(14, "staging-web", "test2")],
          },
        ],
        pools: [],
        volumeGroups: ["test1", "test2", "test3"].map((m) => ({
          member: m,
          name: "pve",
          size: 1.74 * TiB,
          free: 16 * GiB,
        })),
        thinPools: ["test1", "test2"].map((m, i) => ({
          member: m,
          name: "data",
          volumeGroup: "pve",
          size: 1.6 * TiB,
          used: (i === 0 ? 200 : 60) * GiB,
          metadataSize: 16 * GiB,
          metadataUsed: (i === 0 ? 0.4 : 0.1) * GiB,
        })),
        storageReads: [
          { member: "test1", readAt: ago(2) },
          { member: "test2", readAt: ago(2) },
          { member: "test3", error: "the member is offline" },
        ],
      },
    },
  ];
}

export function kubernetes(): S["KubernetesCluster"][] {
  const pod = (
    name: string,
    node: string,
    started: number,
    more: Partial<S["KubernetesPod"]> = {},
  ): S["KubernetesPod"] => ({
    containers: [name.split("-")[0] ?? name],
    default: name.split("-")[0] ?? name,
    name,
    node,
    phase: "Running",
    ready: true,
    restarts: 0,
    started: ago(started),
    ...more,
  });
  const workload = (
    kind: S["KubernetesWorkload"]["kind"],
    namespace: string,
    name: string,
    pods: S["KubernetesPod"][],
    desired = pods.length,
  ): S["KubernetesWorkload"] => {
    const ready = pods.filter((p) => p.ready || p.phase === "Succeeded").length;
    return {
      restartable: kind !== "Job",
      refusal:
        kind === "Job"
          ? "a job runs to its end; it is not restarted"
          : undefined,
      pace: kind === "Deployment" ? "one pod at a time" : "",
      kind,
      namespace,
      name,
      desired,
      ready,
      failed: 0,
      pods,
    };
  };
  const node = (n: number, roles: string[]): S["KubernetesNode"] => ({
    name: `k8s-${String(n)}`,
    ready: "True",
    unschedulable: false,
    roles,
    address: `10.10.0.4${String(n)}`,
    kubelet: "v1.34.2",
    osImage: "Debian GNU/Linux 13 (trixie)",
    milliCpus: 8000,
    memory: 32 * GiB,
    pods: 110,
    machine: 8 + n,
    machineName: `k8s-${String(n)}`,
    physical: n,
    physicalName: `pve${String(n)}`,
  });
  return [
    {
      id: 1,
      name: "apps",
      server: "https://10.10.0.40:6443",
      authorityFingerprint: fingerprint("apps-ca"),
      connectedAt: daysAgo(80),
      readAt: ago(1),
      reachable: true,
      readError: "",
      version: "v1.34.2",
      nodes: [node(1, ["control-plane"]), node(2, []), node(3, [])],
      namespaces: ["default", "kube-system", "monitoring", "shop"],
      workloads: [
        workload("Deployment", "shop", "storefront", [
          pod("storefront-7c9d5b6f4-2kq8x", "k8s-2", 60 * 30),
          pod("storefront-7c9d5b6f4-m4tzr", "k8s-3", 60 * 30),
          pod("storefront-7c9d5b6f4-x9wcp", "k8s-2", 60 * 30),
        ]),
        workload("Deployment", "shop", "orders", [
          pod("orders-5f8b7d9c8-hb2lj", "k8s-3", 60 * 30),
          pod("orders-5f8b7d9c8-qq7vn", "k8s-2", 60 * 30),
        ]),
        workload("Deployment", "shop", "worker", [
          pod("worker-6d4f8c7b5-8rj2d", "k8s-2", 60 * 5),
          pod("worker-6d4f8c7b5-tn5kw", "k8s-3", 50, {
            phase: "Running",
            ready: false,
            restarts: 9,
            waiting: "CrashLoopBackOff",
          }),
        ]),
        {
          ...workload("Job", "shop", "migrate-4-12", [
            pod("migrate-4-12-z7p4c", "k8s-3", 60 * 31, {
              phase: "Succeeded",
              ready: false,
            }),
          ]),
        },
        workload("StatefulSet", "monitoring", "metrics", [
          pod("metrics-0", "k8s-3", 60 * 24 * 6),
        ]),
        workload(
          "DaemonSet",
          "kube-system",
          "kube-proxy",
          [1, 2, 3].map((n) =>
            pod(
              `kube-proxy-${["4x9zq", "b7nhd", "t2c8m"][n - 1] ?? ""}`,
              `k8s-${String(n)}`,
              60 * 24 * 12,
            ),
          ),
        ),
        workload("Deployment", "kube-system", "coredns", [
          pod("coredns-66bc5c9577-9hqzk", "k8s-1", 60 * 24 * 12),
          pod("coredns-66bc5c9577-ws4fd", "k8s-2", 60 * 24 * 12),
        ]),
      ],
    },
  ];
}

export function plan(): S["AddressPlan"] {
  const vlans: S["Vlan"][] = [
    { id: 1, vlanId: 10, name: "servers" },
    { id: 2, vlanId: 20, name: "management" },
    { id: 3, vlanId: 30, name: "cluster" },
    { id: 4, vlanId: 40, name: "test" },
  ];
  const assign = (
    id: number,
    address: string,
    machine: number,
    hostName: string,
    iface = "vmbr0",
  ): S["Assignment"] => ({
    id,
    address,
    machine,
    hostName,
    interface: iface,
    device: "",
    note: "",
  });
  const device = (
    id: number,
    address: string,
    name: string,
    note = "",
  ): S["Assignment"] => ({
    id,
    address,
    machine: 0,
    hostName: "",
    interface: "",
    device: name,
    note,
  });
  return {
    suggestions: [],
    vlans,
    subnets: [
      {
        id: subnetIds.servers,
        network: "10.10.0.0/24",
        vlan: vlans[0],
        gateway: "10.10.0.1",
        dnsServers: ["10.10.0.53"],
        domain: "corp.example",
        purpose: "Servers and their guests",
        reserved: [
          {
            id: 1,
            first: "10.10.0.1",
            last: "10.10.0.9",
            purpose: "Network equipment",
          },
          {
            id: 2,
            first: "10.10.0.60",
            last: "10.10.0.69",
            purpose: "USB sticks",
          },
        ],
        assignments: [
          device(1, "10.10.0.1", "gateway", "the router's address"),
          device(2, "10.10.0.5", "lanvoy", "the Lanvoy machine"),
          assign(3, "10.10.0.11", 1, "pve1"),
          assign(4, "10.10.0.12", 2, "pve2"),
          assign(5, "10.10.0.13", 3, "pve3"),
          assign(6, "10.10.0.20", 15, "backup-1", "ens18"),
          assign(7, "10.10.0.25", 16, "files-1", "ens18"),
          assign(8, "10.10.0.31", 7, "web-1", "ens18"),
          assign(9, "10.10.0.32", 8, "db-1", "ens18"),
          assign(10, "10.10.0.40", 0, "", ""),
          assign(11, "10.10.0.41", 9, "k8s-1", "ens18"),
          assign(12, "10.10.0.42", 10, "k8s-2", "ens18"),
          assign(13, "10.10.0.43", 11, "k8s-3", "ens18"),
          assign(14, "10.10.0.53", 12, "dns-1", "eth0"),
        ].map((a) =>
          a.address === "10.10.0.40"
            ? {
                ...a,
                device: "apps API",
                note: "the Kubernetes API's virtual address",
              }
            : a,
        ),
        nextFree: "10.10.0.21",
        scanning: true,
        unknown: [
          {
            address: "10.10.0.77",
            mac: "3c:22:fb:91:0e:4a",
            seenBy: "pve1",
            lastSeen: ago(14),
            conflict: "",
          },
        ],
      },
      {
        id: subnetIds.management,
        network: "10.20.0.0/24",
        vlan: vlans[1],
        gateway: "10.20.0.1",
        dnsServers: [],
        domain: "",
        purpose: "Management interfaces",
        reserved: [],
        assignments: [
          ...[1, 2, 3].map((n) => ({
            ...assign(
              20 + n,
              `10.20.0.1${String(n)}`,
              n,
              `pve${String(n)}`,
              "management interface",
            ),
          })),
          assign(24, "10.20.0.20", 15, "backup-1", "management interface"),
          ...[1, 2, 3].map((n) => ({
            ...assign(
              24 + n,
              `10.20.0.2${String(n)}`,
              3 + n,
              `test${String(n)}`,
              "management interface",
            ),
          })),
          assign(28, "10.20.0.30", 17, "AS7Q2K9", "management interface"),
          device(29, "10.20.0.2", "sw-core", "management port"),
          device(30, "10.20.0.3", "sw-mgmt", "management port"),
        ],
        nextFree: "10.20.0.4",
        scanning: false,
        unknown: [],
      },
      {
        id: subnetIds.cluster,
        network: "10.30.0.0/24",
        vlan: vlans[2],
        gateway: "",
        dnsServers: [],
        domain: "",
        purpose: "Cluster and storage traffic",
        reserved: [],
        assignments: [1, 2, 3].map((n) =>
          assign(
            30 + n,
            `10.30.0.1${String(n)}`,
            n,
            `pve${String(n)}`,
            "vmbr0.30",
          ),
        ),
        nextFree: "10.30.0.1",
        scanning: false,
        unknown: [],
      },
      {
        id: subnetIds.lab,
        network: "10.40.0.0/24",
        vlan: vlans[3],
        gateway: "10.40.0.1",
        dnsServers: ["10.10.0.53"],
        domain: "test.corp.example",
        purpose: "The test cluster",
        reserved: [
          {
            id: 3,
            first: "10.40.0.200",
            last: "10.40.0.250",
            purpose: "DHCP for test guests",
          },
        ],
        assignments: [
          ...[1, 2, 3].map((n) =>
            assign(40 + n, `10.40.0.1${String(n)}`, 3 + n, `test${String(n)}`),
          ),
        ],
        nextFree: "10.40.0.14",
        scanning: false,
        unknown: [],
      },
    ],
  };
}

export function places(): S["Place"][] {
  const p = (
    id: number,
    parent: number,
    name: string,
    path: string,
    rack = false,
  ): S["Place"] => ({
    id,
    parent,
    name,
    rack,
    height: rack ? 42 : 0,
    path,
  });
  return [
    p(1, 0, "Head office", "Head office"),
    p(2, 1, "Server room", "Head office / Server room"),
    p(3, 2, "Rack A", "Head office / Server room / Rack A", true),
    p(4, 2, "Rack B", "Head office / Server room / Rack B", true),
    p(5, 1, "Store room", "Head office / Store room"),
    p(6, 1, "Second floor", "Head office / Second floor"),
  ];
}

export function assets(): S["Asset"][] {
  const placeOf = new Map(places().map((p) => [p.id, p.path]));
  const a = (
    id: number,
    tag: string,
    name: string,
    kind: S["AssetKind"],
    model: string,
    place: number,
    unit: number,
    units: number,
    more: Partial<S["Asset"]> = {},
  ): S["Asset"] => ({
    id,
    tag,
    name,
    kind,
    maker: kind === "switch" ? "Sample Networks" : "Sample Systems",
    model,
    serialNumber: `AS7P${String(id).padStart(3, "0")}`,
    state: "in use",
    place,
    placePath: placeOf.get(place) ?? "",
    rackUnit: unit,
    rackUnits: units,
    owner: "IT",
    supplier: "Sample Supply Co.",
    purchasedOn: "2024-03-14",
    price: kind === "server" ? "8400.00" : "2100.00",
    currency: "EUR",
    orderReference: `PO-2024-${String(100 + id)}`,
    warrantyEnds: "2029-03-14",
    warrantyProvider: "Sample Systems",
    warranty: "",
    ...more,
  });
  return [
    a(1, "IT-0101", "pve1", "server", "AS-2240", 3, 10, 2, {
      machine: 1,
      machineName: "pve1",
    }),
    a(2, "IT-0102", "pve2", "server", "AS-2240", 3, 12, 2, {
      machine: 2,
      machineName: "pve2",
    }),
    a(3, "IT-0103", "pve3", "server", "AS-2240", 3, 14, 2, {
      machine: 3,
      machineName: "pve3",
    }),
    a(4, "IT-0104", "test1", "server", "AS-1120", 4, 10, 1, {
      machine: 4,
      machineName: "test1",
      purchasedOn: "2021-06-02",
      warrantyEnds: "2026-06-02",
      warranty: "ended",
    }),
    a(5, "IT-0105", "test2", "server", "AS-1120", 4, 11, 1, {
      machine: 5,
      machineName: "test2",
      purchasedOn: "2021-06-02",
      warrantyEnds: "2026-06-02",
      warranty: "ended",
    }),
    a(6, "IT-0106", "test3", "server", "AS-1120", 4, 12, 1, {
      machine: 6,
      machineName: "test3",
      purchasedOn: "2021-06-02",
      warrantyEnds: "2026-06-02",
      warranty: "ended",
    }),
    a(7, "IT-0107", "backup-1", "server", "AS-2360", 3, 20, 3, {
      machine: 15,
      machineName: "backup-1",
      purchasedOn: "2022-01-20",
      warrantyEnds: dateAhead(26),
      warranty: "ends soon",
    }),
    a(8, "IT-0108", "files-1", "server", "Tower 7", 2, 0, 0, {
      maker: "Sample Desktops",
      serialNumber: "TW-22841",
      machine: 16,
      machineName: "files-1",
      price: "1900.00",
    }),
    a(9, "IT-0109", "pve4", "server", "AS-2240", 4, 20, 2, {
      serialNumber: "AS7Q2K9",
      machine: 17,
      machineName: "AS7Q2K9",
      purchasedOn: daysAgo(10).slice(0, 10),
      warrantyEnds: dateAhead(5 * 365),
    }),
    a(10, "IT-0110", "sw-core", "switch", "BL-48X", 3, 40, 1),
    a(11, "IT-0111", "sw-mgmt", "switch", "BL-24G", 3, 41, 1),
    a(12, "IT-0112", "spare SAS disk", "disk", "HD-4000 SAS", 5, 0, 0, {
      state: "spare",
      price: "180.00",
    }),
    a(13, "IT-0113", "ops laptop", "laptop", "Field 14", 6, 0, 0, {
      maker: "Sample Desktops",
      owner: jordan.name,
      price: "1350.00",
    }),
    a(14, "IT-0060", "old-esx", "server", "AS-1000", 5, 0, 0, {
      state: "retired",
      purchasedOn: "2017-09-01",
      warrantyEnds: "2022-09-01",
      warranty: "ended",
    }),
  ];
}

export function catalog(): S["CatalogListing"] {
  const image = (
    id: string,
    state: string,
    file: string,
    size: number,
    more: Partial<S["CatalogImage"]> = {},
  ): S["CatalogImage"] => ({
    id,
    state,
    file,
    size,
    checkedAt: state === "checked" ? daysAgo(3) : undefined,
    reason: "",
    ...more,
  });
  const release = (
    id: string,
    name: string,
    until: string,
    state: string,
    file: string,
    size: number,
    more: Partial<S["CatalogRelease"]> = {},
  ): S["CatalogRelease"] => ({
    id,
    name,
    until,
    offered: true,
    state,
    file,
    size,
    checkedAt: state === "checked" ? daysAgo(3) : undefined,
    reason: "",
    ...more,
  });
  return {
    proxy: "",
    releases: [
      release(
        "debian-13",
        "Debian 13",
        "2028-08-09",
        "checked",
        "debian-13.2.0-amd64-netinst.iso",
        754 * MiB,
        {
          cloud: image(
            "debian-13-cloud",
            "checked",
            "debian-13-genericcloud-amd64.qcow2",
            330 * MiB,
          ),
          template: image("debian-13-template", "not downloaded", "", 0),
        },
      ),
      release("debian-12", "Debian 12", "2026-06-10", "not downloaded", "", 0, {
        offered: false,
        reason: "its security support has ended",
      }),
      release(
        "ubuntu-24.04",
        "Ubuntu 24.04 LTS",
        "2029-05-31",
        "downloading",
        "ubuntu-24.04.3-live-server-amd64.iso",
        0,
        {
          received: 1.9 * GiB,
          total: 3.1 * GiB,
          cloud: image("ubuntu-24.04-cloud", "waiting", "", 0),
        },
      ),
      release(
        "proxmox-ve-9",
        "Proxmox VE 9",
        "2028-08-31",
        "checked",
        "proxmox-ve_9.1-1.iso",
        1.6 * GiB,
      ),
      release(
        "proxmox-backup-server-4",
        "Proxmox Backup Server 4",
        "2028-08-31",
        "not downloaded",
        "",
        0,
      ),
    ],
  };
}

export function people(): S["Account"][] {
  const key = (seed: string, comment: string, days: number): S["SSHKey"] => ({
    fingerprint: fingerprint(seed),
    comment,
    addedAt: daysAgo(days),
  });
  return [
    {
      person: sam.id,
      name: sam.name,
      username: "sam",
      role: "admin",
      state: "active",
      replaced: false,
      createdAt: daysAgo(200),
      scopes: [],
      keys: [key("sam", "sam@laptop", 200)],
    },
    {
      person: jordan.id,
      name: jordan.name,
      username: "jordan",
      role: "engineer",
      state: "active",
      replaced: false,
      createdAt: daysAgo(150),
      scopes: [
        { cluster: 1, clusterName: "core", level: "whole" },
        { kubernetes: 1, kubernetesName: "apps", level: "whole" },
        { machine: 16, hostName: "files-1", level: "whole" },
      ],
      keys: [key("jordan", "jordan@workstation", 150)],
    },
    {
      person: priya.id,
      name: priya.name,
      username: "priya",
      role: "engineer",
      state: "active",
      replaced: false,
      createdAt: daysAgo(40),
      scopes: [
        { cluster: 2, clusterName: "test", level: "whole" },
        { kubernetes: 1, kubernetesName: "apps", level: "workloads" },
      ],
      keys: [key("priya", "priya@laptop", 40)],
    },
    {
      person: 4,
      name: "Chris Novak",
      username: "chris",
      role: "engineer",
      state: "pending",
      replaced: false,
      createdAt: daysAgo(1),
      scopes: [{ cluster: 2, clusterName: "test", level: "guests" }],
      keys: [],
    },
    {
      person: 5,
      name: "Taylor Brooks",
      username: "taylor",
      role: "engineer",
      state: "disabled",
      replaced: false,
      createdAt: daysAgo(300),
      scopes: [],
      keys: [],
    },
  ];
}

export function flags(): S["Flag"][] {
  return [
    {
      subject: "pool health:1:pve3:tank",
      kind: "pool health",
      level: "act now",
      message:
        "The pool tank on pve3 is degraded: sdc is FAULTED with 23 write errors.",
      raisedAt: ago(48),
      thing: { kind: "cluster", id: 1, name: "core" },
    },
    {
      subject: "unreachable:6",
      kind: "unreachable",
      level: "act now",
      message: "test3 has not answered for 32 minutes: no route to host.",
      raisedAt: ago(30),
      thing: { kind: "machine", id: 6, name: "test3" },
    },
    {
      subject: "workload:1:shop:Deployment:worker",
      kind: "workload",
      level: "attention",
      message:
        "The deployment shop/worker has 1 of 2 pods ready: worker-6d4f8c7b5-tn5kw is in CrashLoopBackOff.",
      raisedAt: ago(45),
      thing: { kind: "kubernetes cluster", id: 1, name: "apps" },
    },
    {
      subject: "security updates:1",
      kind: "security updates",
      level: "attention",
      message:
        "4 security updates wait on pve1, and it needs a restart after them.",
      raisedAt: ago(60 * 20),
      thing: { kind: "machine", id: 1, name: "pve1" },
    },
    {
      subject: "service:16:backup-sync.service",
      kind: "service",
      level: "attention",
      message:
        "backup-sync.service failed on files-1: it ended with exit-code.",
      raisedAt: ago(60 * 7),
      thing: { kind: "machine", id: 16, name: "files-1" },
    },
    {
      subject: "unknown addresses:1",
      kind: "unknown addresses",
      level: "attention",
      message:
        "10.10.0.77 is in use in 10.10.0.0/24 outside the plan, seen by pve1.",
      raisedAt: ago(60 * 3),
      thing: { kind: "subnet", id: 1, name: "10.10.0.0/24" },
    },
    {
      subject: "warranty:7",
      kind: "warranty",
      level: "attention",
      message: `The warranty of backup-1 ends on ${dateAhead(26)}.`,
      raisedAt: daysAgo(4),
      thing: { kind: "asset", id: 7, name: "backup-1" },
    },
    {
      subject: "unprotected guests:1",
      kind: "unprotected guests",
      level: "attention",
      message: "dns-1 in core is in no backup job.",
      raisedAt: daysAgo(6),
      thing: { kind: "cluster", id: 1, name: "core" },
      acknowledgment: {
        person: jordan.id,
        name: jordan.name,
        at: daysAgo(5),
        note: "Rebuilt from its configuration; no backup needed.",
        level: "attention",
      },
    },
  ];
}

/** A change's report, with its steps' results. */
function report(
  change: number,
  requestedBy: S["Person"],
  state: S["Report"]["state"],
  at: number,
  steps: [string, S["StepReport"]["result"], Partial<S["StepReport"]>?][],
  more: Partial<S["Report"]> = {},
): S["Report"] {
  return {
    change,
    requestedBy,
    state,
    undoes: 0,
    approvalReasons: [],
    runs:
      state === "previewed"
        ? []
        : [{ attempt: 1, startedBy: requestedBy, startedAt: ago(at) }],
    steps: steps.map(([name, result, extra], i) => ({
      position: i + 1,
      name,
      stops: [],
      destroys: [],
      undoable: false,
      reverts: false,
      result,
      reason: "",
      ...extra,
    })),
    ...more,
  };
}

export function changes(): S["Report"][] {
  return [
    report(
      101,
      jordan,
      "succeeded",
      60 * 26,
      [
        ["Install 3 updates on db-1, 2 of them for security", "succeeded"],
        [
          "Restart db-1, as its new C library needs",
          "succeeded",
          { stops: ["db-1"] },
        ],
      ],
      {
        approvalReasons: ["db-1 asks for approval of every change."],
        approval: {
          approvedBy: sam,
          approvedAt: ago(60 * 26 + 5),
          selfApproval: false,
          reason: "",
        },
      },
    ),
    report(102, jordan, "failed", 50, [
      [
        "Restart the deployment shop/worker, one pod at a time",
        "failed",
        {
          reason:
            "worker-6d4f8c7b5-tn5kw did not become ready in 5 minutes: it is in CrashLoopBackOff.",
        },
      ],
    ]),
    report(103, sam, "running", 6, [
      ["Check that pve2 has room for web-1", "succeeded"],
      [
        "Move web-1 from pve1 to pve2 while it runs",
        "running",
        { progress: "18.2 GiB of 40 GiB copied" },
      ],
      ["Check that web-1 answers on pve2", "not run"],
    ]),
    report(
      104,
      priya,
      "previewed",
      0,
      [
        [
          "Start AS7Q2K9 from the wiping image, as virtual media",
          "not run",
          { stops: ["AS7Q2K9"] },
        ],
        [
          "Wipe nvme0n1 and nvme1n1 of AS7Q2K9",
          "not run",
          {
            destroys: ["everything on nvme0n1 and nvme1n1 of AS7Q2K9"],
          },
        ],
      ],
      {
        approvalReasons: ["It destroys data, so it always needs approval."],
      },
    ),
    report(105, sam, "succeeded", 60 * 24 * 30, [
      [
        "Add the backup job nightly to core, for 5 guests, each night at 01:30",
        "succeeded",
        { undoable: true },
      ],
    ]),
    report(106, sam, "succeeded", 60 * 24 * 3, [
      [
        "Set the time zone of files-1 to Europe/Berlin",
        "succeeded",
        { undoable: true },
      ],
    ]),
  ];
}

/** The history, newest first, each entry with the things it is about. */
export function history(): { entry: S["Entry"]; things: string[] }[] {
  const e = (
    at: number,
    kind: S["EntryKind"],
    who: S["Person"] | string,
    summary: string,
    things: string[],
    more: Partial<S["Entry"]> = {},
  ) => ({
    entry: {
      at: ago(at),
      kind,
      who: typeof who === "string" ? who : who.name,
      person: typeof who === "string" ? undefined : who.id,
      summary,
      ...more,
    },
    things,
  });
  return [
    e(
      6,
      "run",
      sam,
      "Started change 103: move web-1 from pve1 to pve2.",
      ["machine:7", "machine:1", "machine:2", "cluster:1"],
      { change: 103, machine: 7, machineName: "web-1" },
    ),
    e(
      9,
      "change",
      priya,
      "Previewed change 104: wipe the disks of AS7Q2K9.",
      ["machine:17", "asset:9"],
      { change: 104, machine: 17, machineName: "AS7Q2K9" },
    ),
    e(
      14,
      "outside change",
      "pve1",
      "A guest with MAC address 3c:22:fb:91:0e:4a appeared on 10.10.0.77, outside the plan.",
      ["subnet:1", "machine:1"],
    ),
    e(
      32,
      "machine lost",
      "Lanvoy",
      "test3 stopped answering: no route to host.",
      ["machine:6", "cluster:2"],
      { machine: 6, machineName: "test3" },
    ),
    e(
      48,
      "outside change",
      "Lanvoy",
      "The pool tank on pve3 became degraded: sdc faulted.",
      ["cluster:1", "machine:3"],
      { machine: 3, machineName: "pve3" },
    ),
    e(
      50,
      "run",
      jordan,
      "Change 102 failed: shop/worker did not become ready.",
      ["kubernetes:1"],
      { change: 102 },
    ),
    e(
      62,
      "terminal session",
      jordan,
      "Opened a terminal on k8s-2.",
      ["machine:10", "kubernetes:1"],
      { machine: 10, machineName: "k8s-2" },
    ),
    e(60 * 4, "note edit", sam, "Edited the note of core.", ["cluster:1"], {
      noteVersion: 7,
    }),
    e(
      60 * 7,
      "outside change",
      "files-1",
      "backup-sync.service failed.",
      ["machine:16"],
      { machine: 16, machineName: "files-1" },
    ),
    e(
      60 * 9,
      "backup",
      "Lanvoy",
      "Backed Lanvoy up to s3.backup.example, 184 MiB.",
      [],
    ),
    e(
      60 * 26,
      "run",
      jordan,
      "Change 101 succeeded: 3 updates installed on db-1, which restarted.",
      ["machine:8", "cluster:1"],
      { change: 101, machine: 8, machineName: "db-1" },
    ),
    e(
      60 * 26 + 5,
      "approval",
      sam,
      "Approved change 101 of Jordan Lee.",
      ["machine:8", "cluster:1"],
      { change: 101, about: jordan },
    ),
    e(
      60 * 27,
      "change",
      jordan,
      "Previewed change 101: install 3 updates on db-1.",
      ["machine:8", "cluster:1"],
      { change: 101, machine: 8, machineName: "db-1" },
    ),
    e(
      60 * 24 * 1 + 30,
      "machine observed",
      "Lanvoy",
      "AS7Q2K9 started from a USB stick and was inspected: 2 NVMe disks, 2 network cards.",
      ["machine:17", "asset:9"],
      { machine: 17, machineName: "AS7Q2K9" },
    ),
    e(60 * 24 * 2, "USB stick", sam, "Made a USB stick for 10.10.0.0/24.", [
      "subnet:1",
    ]),
    e(
      60 * 24 * 2 + 40,
      "inventory edit",
      sam,
      "Added pve4 to Rack B, units 20 to 21.",
      ["asset:9"],
    ),
    e(
      60 * 24 * 3,
      "run",
      sam,
      "Change 106 succeeded: the time zone of files-1 is Europe/Berlin.",
      ["machine:16"],
      { change: 106, machine: 16, machineName: "files-1" },
    ),
    e(
      60 * 24 * 5,
      "flag acknowledged",
      jordan,
      "Acknowledged that dns-1 is in no backup job: rebuilt from its configuration.",
      ["cluster:1", "machine:12"],
      { about: jordan },
    ),
    e(
      60 * 24 * 8,
      "account created",
      sam,
      "Created the account of Chris Novak, an engineer of test.",
      [],
      { about: { id: 4, name: "Chris Novak" } },
    ),
    e(
      60 * 24 * 30,
      "run",
      sam,
      "Change 105 succeeded: the backup job nightly covers 5 guests of core.",
      ["cluster:1"],
      { change: 105 },
    ),
    e(
      60 * 24 * 40,
      "account created",
      sam,
      "Created the account of Priya Nair, an engineer of test.",
      [],
      { about: priya },
    ),
  ];
}

export function notes(): S["Note"][] {
  return [
    {
      thing: "company",
      name: "the company",
      kind: "company",
      text: "# Infrastructure notes\n\nThe server room is on the ground floor; the key is at reception.\n\n- Out of hours, call the on-call engineer first.\n- The internet line's support number is on the router.",
      version: 4,
      editedBy: sam.name,
      editedAt: daysAgo(12),
    },
    {
      thing: "cluster:1",
      name: "core",
      kind: "Proxmox VE cluster",
      text: "Production. Changes to core run in the Tuesday or Thursday evening window unless something is down.\n\ntank on pve3 holds the archive disks of the wiki; it is not backed up by the nightly job.",
      version: 3,
      editedBy: sam.name,
      editedAt: ago(60 * 4),
    },
    {
      thing: "machine:16",
      name: "files-1",
      kind: "physical machine",
      text: "The tower under the desk in the server room. Shares: projects, scans, finance (finance is read-only for engineers).",
      version: 1,
      editedBy: jordan.name,
      editedAt: daysAgo(60),
    },
    {
      thing: "subnet:1",
      name: "10.10.0.0/24",
      kind: "subnet",
      text: "The router hands out nothing here: every address is set by hand or by Lanvoy.",
      version: 2,
      editedBy: sam.name,
      editedAt: daysAgo(90),
    },
  ];
}

export function backupServer(): S["BackupServer"] {
  return {
    machine: 15,
    name: "backup-1",
    fingerprint:
      "a4:7e:19:0c:52:b3:6d:e8:91:2f:44:c0:7a:18:5e:d2:9b:31:6c:f0:85:4a:2d:e7:13:b9:60:c8:3f:72:a1:5d",
    connectedAt: daysAgo(100),
    readAt: ago(2),
    missedReads: 0,
    datastores: [
      {
        name: "main",
        path: "/mnt/datastore/main",
        total: 29 * TiB,
        used: 6.4 * TiB,
        available: 22.6 * TiB,
        cluster: "core",
      },
    ],
    attachments: [
      {
        cluster: 1,
        clusterName: "core",
        datastore: "main",
        storage: "backup-1",
        keyFingerprint: "3f:9a:c1:72:0e:5b:d4:88:1c:6f:a2:39:e0:47:b5:d1",
        keyCreatedAt: daysAgo(100),
        keyFor: sam.name,
        keyShownAt: daysAgo(100),
        attached: true,
        keyWaiting: false,
        keyYours: true,
      },
    ],
  };
}

export function clusterBackups(cluster: number): S["ClusterBackups"] {
  if (cluster !== 1) {
    return {
      retention: [],
      jobs: [],
      runs: [],
      unprotected: [
        { machine: 13, name: "ci-1", outsideJobs: [] },
        { machine: 14, name: "staging-web", outsideJobs: [] },
      ],
      outsideJobs: [],
      guests: [],
    };
  }
  const covered = [7, 8, 9, 10, 11];
  const names: Record<number, string> = {
    7: "web-1",
    8: "db-1",
    9: "k8s-1",
    10: "k8s-2",
    11: "k8s-3",
  };
  const nodes: Record<number, string> = {
    7: "pve1",
    8: "pve2",
    9: "pve1",
    10: "pve2",
    11: "pve3",
  };
  const runs: S["BackupRun"][] = [0, 1, 2].flatMap((day) =>
    ["pve1", "pve2", "pve3"].map((m, i) => ({
      id: 300 - day * 3 - i,
      job: 1,
      jobName: "nightly",
      member: m,
      byLanvoy: true,
      startedAt: ago(day * 24 * 60 + 60 * 8 + 30),
      endedAt: ago(day * 24 * 60 + 60 * 8 + 10 - i * 4),
      status: "OK",
      guests: covered
        .filter((g) => nodes[g] === m)
        .map((g) => ({
          guestId: 100 + g - 6,
          machine: g,
          name: names[g] ?? "",
          ok: true,
        })),
    })),
  );
  return {
    retention: [
      {
        server: 15,
        serverName: "backup-1",
        storage: "backup-1",
        datastore: "main",
        keepDaily: 7,
        keepWeekly: 4,
        keepMonthly: 6,
      },
    ],
    jobs: [
      {
        id: 1,
        name: "nightly",
        server: 15,
        serverName: "backup-1",
        storage: "backup-1",
        days: ["mon", "tue", "wed", "thu", "fri", "sat", "sun"],
        at: "01:30",
        timeZone: "Etc/UTC",
        schedule: "daily 01:30",
        covers: "guests",
        guests: covered,
        coverText: "5 guests",
        covered: covered.map((g) => names[g] ?? ""),
        nextRun: ahead(60 * 7),
        writtenAt: daysAgo(30),
      },
    ],
    runs,
    unprotected: [{ machine: 12, name: "dns-1", outsideJobs: [] }],
    outsideJobs: [],
    guests: covered.map((g) => ({
      machine: g,
      name: names[g] ?? "",
      kind: "qemu",
      exists: true,
      built: true,
      count: 17,
      latest: ago(60 * 8 + 20),
      failedVerification: 0,
    })),
  };
}

export function guestBackups(
  machine: number,
  name: string,
): S["GuestBackup"][] {
  return Array.from({ length: 7 }, (_, day) => ({
    server: 15,
    serverName: "backup-1",
    storage: "backup-1",
    kind: "qemu",
    guestId: 100 + machine - 6,
    guestName: name,
    built: true,
    takenAt: ago(day * 24 * 60 + 60 * 8 + 20),
    job: 1,
    jobName: "nightly",
    notes: `${name} nightly`,
    size: (machine === 8 ? 212 : 18) * GiB + day * 120 * MiB,
    encrypted: true,
    keyFingerprint: "3f:9a:c1:72:0e:5b:d4:88:1c:6f:a2:39:e0:47:b5:d1",
    verified: day < 3 ? "ok" : "",
    verifiedAt: day < 3 ? ago(day * 24 * 60 + 60 * 6) : undefined,
  }));
}

export function sticks(): S["Stick"][] {
  return [
    {
      id: 1,
      madeBy: sam.id,
      madeByName: sam.name,
      madeAt: daysAgo(2),
      expiresAt: ahead(60 * 24 * 5),
      subnet: subnetIds.servers,
      address: "10.10.0.60",
      machine: 17,
      machineName: "AS7Q2K9",
      startedAt: ago(60 * 24 + 35),
    },
    {
      id: 2,
      madeBy: priya.id,
      madeByName: priya.name,
      madeAt: ago(60 * 3),
      expiresAt: ahead(60 * 24 * 7 - 180),
      subnet: subnetIds.lab,
      address: "10.40.0.60",
    },
  ];
}

export function documentationGroups(
  ms: S["Machine"][],
  cs: S["Cluster"][],
  ks: S["KubernetesCluster"][],
  as: S["Asset"][],
  subnets: S["PlanSubnet"][],
): S["DocumentationGroup"][] {
  const byTitle = (
    a: S["DocumentationPageRef"],
    b: S["DocumentationPageRef"],
  ) => a.title.localeCompare(b.title);
  const kindOf = (m: S["Machine"]) =>
    m.cluster?.guest
      ? m.cluster.guest.kind === "lxc"
        ? "container"
        : "virtual machine"
      : m.cluster
        ? "member"
        : m.physical
          ? "physical machine"
          : "virtual machine";
  return [
    {
      name: "Lanvoy",
      pages: [
        { page: "overview", title: "Overview" },
        { page: "plan", title: "Address plan" },
        { page: "clusters", title: "Clusters" },
        { page: "locations", title: "Locations" },
        { page: "flags", title: "Flags" },
      ],
    },
    {
      name: "Clusters",
      pages: [
        ...cs.map((c) => ({
          page: `cluster-${String(c.id)}`,
          title: c.name,
          kind: "Proxmox VE cluster",
        })),
        ...ks.map((k) => ({
          page: `kubernetes-${String(k.id)}`,
          title: k.name,
          kind: "Kubernetes cluster",
        })),
      ].sort(byTitle),
    },
    ...cs.map((c) => ({
      name: `Machines in the cluster ${c.name}`,
      pages: ms
        .filter((m) => m.cluster?.id === c.id)
        .map((m) => ({
          page: `machine-${String(m.id)}`,
          title: m.hostName,
          kind: kindOf(m),
        }))
        .sort(byTitle),
    })),
    {
      name: "Machines in no cluster",
      pages: ms
        .filter((m) => !m.cluster)
        .map((m) => ({
          page: `machine-${String(m.id)}`,
          title: m.hostName,
          kind: kindOf(m),
        }))
        .sort(byTitle),
    },
    {
      name: "Subnets",
      pages: subnets.map((s) => ({
        page: `subnet-${String(s.id)}`,
        title: s.network,
        kind: "subnet",
      })),
    },
    {
      name: "Assets",
      pages: as
        .map((a) => ({
          page: `asset-${String(a.id)}`,
          title: a.name,
          kind: a.kind,
        }))
        .sort(byTitle),
    },
  ];
}

/** Everything the stand-in API answers from, which mutations change. */
export function sample() {
  return {
    session: {
      person: sam.id,
      name: sam.name,
      role: "admin",
      startedAt: ago(35),
      notices: [],
    } satisfies S["Session"] as S["Session"],
    machines: machines(),
    clusters: clusters(),
    kubernetes: kubernetes(),
    plan: plan(),
    places: places(),
    assets: assets(),
    catalog: catalog(),
    people: people(),
    flags: flags(),
    changes: changes(),
    history: history(),
    notes: notes(),
    noteVersions: [] as S["NoteVersion"][],
    sticks: sticks(),
    backupServer: backupServer(),
    emergencyKeys: {
      keys: [
        "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIK3vX9nq2b7e4Rk0pYt6m1cWz8a5L0fD2hJ7sQ4uE9xB emergency-safe-1",
      ],
    } satisfies S["EmergencyKeys"],
    ownKeys: [
      { fingerprint: samKey, comment: "sam@laptop", addedAt: daysAgo(200) },
    ] satisfies S["SSHKey"][],
    certificate: {
      fingerprint: "SHA256:9c:41:7a:e2:0b:5d:c8:16:f3:6e:a9:24:d0:87:3b:5f",
      names: ["lanvoy.corp.example", "10.10.0.5"],
      issuer: "Lanvoy (self-signed)",
      notBefore: daysAgo(200),
      notAfter: ahead(60 * 24 * 165),
    } satisfies S["Certificate"],
    mail: {
      settings: {
        host: "smtp.corp.example",
        port: 587,
        security: "starttls",
        hasAuthority: true,
        username: "lanvoy",
        sender: "lanvoy@corp.example",
        recipients: ["it@corp.example"],
        link: "https://lanvoy.corp.example",
      },
    } satisfies S["MailSetup"] as S["MailSetup"],
    export: {
      settings: {
        enabled: true,
        at: "02:00",
        kind: "sftp",
        place: "files-1:/srv/docs",
        host: "10.10.0.25",
        port: 22,
        username: "lanvoy-docs",
        folder: "/srv/docs",
        hostKeyFingerprint: fingerprint("files-1-host"),
      },
      state: {
        attemptedAt: ago(60 * 9 - 30),
        writtenAt: ago(60 * 9 - 30),
        written: "41 pages",
      },
      publicKey:
        "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIM2pq8Rz0vN4a7kYx1LhW3eT9bJ5cF6dG2sU8oQ1iK4r lanvoy-docs",
      keepDays: 30,
    } satisfies S["ExportSetup"] as S["ExportSetup"],
    updates: {
      installed: "0.4.2",
      newest: "0.4.3",
      kind: "fix",
      checkedAt: ago(90),
      updating: false,
      window: { days: ["saturday"], startHour: 3 },
      updates: [
        {
          at: daysAgo(21),
          startedBy: sam.name,
          from: "0.4.1",
          to: "0.4.2",
          kind: "fix",
          outcome: "succeeded",
        },
        {
          at: daysAgo(48),
          from: "0.3.9",
          to: "0.4.1",
          kind: "feature",
          outcome: "succeeded",
        },
      ],
    } satisfies S["Updates"] as S["Updates"],
    backups: {
      destination: {
        endpoint: "https://s3.backup.example",
        bucket: "lanvoy",
        prefix: "head-office/",
        accessKey: "SAMPLEKEY0EXAMPLE",
        hasAuthority: true,
      },
      backups: Array.from({ length: 7 }, (_, day) => ({
        at: ago(day * 24 * 60 + 60 * 9),
        endpoint: "https://s3.backup.example",
        bucket: "lanvoy",
        object: `head-office/lanvoy-${daysAgo(day).slice(0, 10)}.tar.age`,
        succeeded: day !== 4,
        size: day !== 4 ? (184 - day) * MiB : undefined,
        sha256:
          day !== 4
            ? `e3b0c44298fc1c149afbf4c8996fb924${String(27 + day)}ae41e4649b934ca495991b7852b855`.slice(
                0,
                64,
              )
            : undefined,
        reason:
          day === 4 ? "the bucket answered 503 Service Unavailable" : undefined,
      })),
    } satisfies S["Backups"] as S["Backups"],
  };
}

export type Sample = ReturnType<typeof sample>;
