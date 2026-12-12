import ipaddr from "ipaddr.js"

const domainLabelPattern = /^[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?$/

export function parseHost(value: string, allowIP: boolean) {
  const host = value.trim()
  if (ipaddr.isValidCIDR(host)) {
    const [address, bits] = ipaddr.parseCIDR(host)
    return `${address.toString()}/${bits}`
  }
  if (ipaddr.isValid(host)) {
    return allowIP ? host : undefined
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
