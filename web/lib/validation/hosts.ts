import ipaddr from "ipaddr.js"

const domainLabelPattern = /^[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?$/

export function parseHost(value: string, allowIP: boolean) {
  const host = value.trim()
  if (ipaddr.isValidCIDR(host)) {
    const [address, bits] = ipaddr.parseCIDR(host)
    return `${address.toString()}/${bits}`
  }
  if (ipaddr.isValid(host)) {
    return allowIP ? ipaddr.parse(host).toString() : undefined
  }
  if (host.startsWith("**.")) {
    const domain = parseDomain(host.slice(3))
    return domain ? `**.${domain}` : undefined
  }
  if (host.startsWith("*.")) {
    const domain = parseDomain(host.slice(2))
    return domain ? `*.${domain}` : undefined
  }
  if (host.includes("*")) {
    return undefined
  }
  return parseDomain(host)
}

function parseDomain(value: string) {
  const domain = value.trim().replace(/\.$/, "")
  if (domain.length === 0 || domain.length > 253 || domain.includes("..")) {
    return undefined
  }
  if (ipaddr.isValid(domain)) {
    return undefined
  }
  if (!domain.split(".").every((label) => domainLabelPattern.test(label))) {
    return undefined
  }
  return domain.toLowerCase()
}

// Mirrors networkpolicy.CheckPublicCIDR and CheckHost. The gateway remains the
// authority. It also rejects non-ICANN names and wildcards over public suffixes.
const reservedRanges = [
  "0.0.0.0/8",
  "127.0.0.0/8",
  "224.0.0.0/3",
  "::/96",
  "::ffff:0:0/96",
  "64:ff9b::/96",
  "64:ff9b:1::/48",
  "ff00::/8",
  "169.254.0.0/16",
  "100.100.100.200/32",
  "168.63.129.16/32",
  "192.0.0.192/32",
  "fe80::/10",
  "fd00:ec2::254/128",
].map((range) => ipaddr.parseCIDR(range))

const privateRanges = [
  "10.0.0.0/8",
  "100.64.0.0/10",
  "172.16.0.0/12",
  "192.168.0.0/16",
  "fc00::/7",
].map((range) => ipaddr.parseCIDR(range))

function within(ranges: [ipaddr.IPv4 | ipaddr.IPv6, number][], host: string) {
  const [address, bits] = ipaddr.parseCIDR(host)
  return ranges.some(
    ([range, rangeBits]) =>
      range.kind() === address.kind() && rangeBits <= bits && address.match(range, rangeBits)
  )
}

// The gateway carves reserved and private ranges out of a wider Sandbox range,
// but a secret must never be sent to them.
export function spansNonPublic(host: string) {
  if (!ipaddr.isValidCIDR(host)) return false
  const [address, bits] = ipaddr.parseCIDR(host)
  return [...reservedRanges, ...privateRanges].some(
    ([range, rangeBits]) =>
      range.kind() === address.kind() && rangeBits > bits && range.match(address, bits)
  )
}

const serviceHost = /^[^.]+\.[^.]+\.svc\.cluster\.local$/

/** Only a resource on a customer cluster may name a private destination. */
export function tenantHostError(host: string, allowPrivate = false): string | undefined {
  if (ipaddr.isValid(host)) {
    const address = ipaddr.parse(host)
    return tenantHostError(
      `${address.toString()}/${address.kind() === "ipv4" ? 32 : 128}`,
      allowPrivate
    )
  }
  if (ipaddr.isValidCIDR(host)) {
    if (within(reservedRanges, host)) {
      return "Must not reach loopback, link-local, metadata, multicast, or other reserved addresses"
    }
    return !allowPrivate && within(privateRanges, host)
      ? "Must not reach private networks"
      : undefined
  }
  if (allowPrivate && serviceHost.test(host) && !host.startsWith("*")) return undefined
  const wildcard = host.startsWith("*.") || host.startsWith("**.")
  const labels = host.replace(/^\*{1,2}\./, "").split(".")
  const last = labels.at(-1)!
  if (last === "localhost") return "Must not be localhost"
  if (labels.length === 1) {
    return wildcard
      ? "Wildcards must not cover a top-level domain"
      : "Use a fully qualified domain name"
  }
  if (
    last === "svc" ||
    last === "pod" ||
    labels.slice(-2).join(".") === "cluster.local" ||
    labels[2] === "svc"
  ) {
    return allowPrivate
      ? "Name a service as name.namespace.svc.cluster.local"
      : "Must not be an internal service name"
  }
  if (/^\d+$/.test(last)) return "Use a valid domain name"
  return undefined
}
