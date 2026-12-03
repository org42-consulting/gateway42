// Package host reads and runs things on the Mac gateway42 shares with oMLX:
// host readings (CPU, GPU, memory, disk, thermal), the oMLX server log, and
// the launchd supervisor that runs oMLX. Every external tool goes through a
// Runner, so tests never touch this Mac.
package host
