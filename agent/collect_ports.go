package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	gw "homelab-agent/internal/gateway"
)

type rawPortRead struct {
	name     string
	state    string
	speed    int
	speedOK  bool
	duplex   string
	driver   string
	virtual  bool
	rxB      uint64
	rxOK     bool
	txB      uint64
	txOK     bool
	crc      uint64
	crcOK    bool
	sampleAt time.Time
}

func readSysfsPorts(wanPort string) ([]rawPortRead, map[string]bool) {
	reads := make([]rawPortRead, 0, 6)
	present := make(map[string]bool, 6)
	names := make([]string, 0, 7)
	for i := 0; i < 6; i++ {
		names = append(names, fmt.Sprintf("eth%d", i))
	}
	if regexpIface(wanPort) && wanPort != "." && wanPort != ".." {
		names = append(names, wanPort)
	}
	for _, name := range names {
		if present[name] {
			continue
		}
		base := filepath.Join("/sys/class/net", name)
		if _, err := os.Stat(base); err != nil {
			continue
		}
		present[name] = true
		state := readTrim(filepath.Join(base, "operstate"))
		if state == "unknown" && readTrim(filepath.Join(base, "carrier")) == "1" {
			state = "up"
		}
		speed, speedErr := strconv.Atoi(readTrim(filepath.Join(base, "speed")))
		speedOK := speedErr == nil && speed > 0
		duplex := readTrim(filepath.Join(base, "duplex"))
		if duplex == "" || duplex == "unknown" {
			duplex = "--"
		} else {
			duplex = strings.ToUpper(duplex[:1]) + duplex[1:]
		}
		rxB, rxErr := strconv.ParseUint(readTrim(filepath.Join(base, "statistics/rx_bytes")), 10, 64)
		txB, txErr := strconv.ParseUint(readTrim(filepath.Join(base, "statistics/tx_bytes")), 10, 64)
		crc, crcErr := strconv.ParseUint(readTrim(filepath.Join(base, "statistics/rx_crc_errors")), 10, 64)
		driver := ""
		if tgt, err := os.Readlink(filepath.Join(base, "device/driver")); err == nil {
			driver = filepath.Base(tgt)
		}
		reads = append(reads, rawPortRead{
			name:     name,
			state:    state,
			speed:    speed,
			speedOK:  speedOK,
			duplex:   duplex,
			driver:   driver,
			virtual:  isVirtualNetDriver(driver),
			rxB:      rxB,
			rxOK:     rxErr == nil,
			txB:      txB,
			txOK:     txErr == nil,
			crc:      crc,
			crcOK:    crcErr == nil,
			sampleAt: time.Now(),
		})
	}
	return reads, present
}

func (a *Agent) samplePortsNow() {
	// Read all /sys/class/net files completely OUTSIDE domain locks so slow NIC/sysfs calls never block telemetry.
	wan := gw.ReadWANStatus(context.Background())
	reads, present := readSysfsPorts(wan.Port())
	applyPortReads(a, reads, present, time.Now(), wan)
}

func applyPortReads(a *Agent, reads []rawPortRead, present map[string]bool, now time.Time, wan gw.WANStatus) {
	wanPort := wan.Port()
	ports := make([]PortTelemetry, 0, len(reads))
	histSamples := make([]portSampleInput, 0, len(reads))

	a.rates.mu.Lock()
	// Drop stale baselines for interfaces that temporarily vanished so reappearance re-baselines cleanly
	for k := range a.rates.prevPortSamples {
		if !present[k] {
			delete(a.rates.prevPortSamples, k)
		}
	}
	if a.rates.wanPort != wanPort {
		if a.rates.wanPort != "" {
			a.rates.wanRates = nil
		}
		a.rates.wanPort = wanPort
		delete(a.rates.prevPortSamples, wanPort)
	}
	if !present[wanPort] {
		a.rates.wanRatePending = true
	}
	for _, rd := range reads {
		linkUp := rd.state == "up"
		var rxMbps, txMbps float64
		var rxDelta, txDelta uint64
		var rxDeltaValid, txDeltaValid, ratesValid bool
		if linkUp {
			if prev, ok := a.rates.prevPortSamples[rd.name]; ok {
				dt := rd.sampleAt.Sub(prev.ts).Seconds()
				if rd.name == wanPort {
					if dt > 0.2 && prev.rxValid && prev.txValid && rd.rxOK && rd.txOK {
						nextRates := appendRate(a.rates.wanRates, rd.sampleAt, dt, rd.txB, rd.rxB, prev.txB, prev.rxB)
						a.rates.wanRates = nextRates
						a.rates.wanRatePending = len(nextRates) == 0
					} else {
						a.rates.wanRatePending = true
					}
				}
				if dt > 0 && prev.rxValid && rd.rxOK && rd.rxB >= prev.rxB {
					rxDelta = rd.rxB - prev.rxB
					rxDeltaValid = true
				}
				if dt > 0 && prev.txValid && rd.txOK && rd.txB >= prev.txB {
					txDelta = rd.txB - prev.txB
					txDeltaValid = true
				}
				// Match live_rates.go (dt > 0.2 && dt <= 6) for instantaneous Mbps validity
				if dt > 0.2 && dt <= 6 && rxDeltaValid && txDeltaValid {
					ratesValid = true
					rxMbps = round3(float64(rxDelta) * 8.0 / 1e6 / dt)
					txMbps = round3(float64(txDelta) * 8.0 / 1e6 / dt)
				}
			} else if rd.name == wanPort {
				// First sample after startup, disconnect, or vanish establishes baseline only.
				a.rates.wanRatePending = true
			}
			if rd.rxOK || rd.txOK {
				a.rates.prevPortSamples[rd.name] = prevPortState{
					ts:      rd.sampleAt,
					rxB:     rd.rxB,
					txB:     rd.txB,
					rxValid: rd.rxOK,
					txValid: rd.txOK,
				}
			} else {
				delete(a.rates.prevPortSamples, rd.name)
			}
		} else {
			// Link down: drop baseline so no rates are reported while down and reconnection re-baselines cleanly
			delete(a.rates.prevPortSamples, rd.name)
			if rd.name == wanPort {
				a.rates.wanRatePending = true
			}
		}

		status := "down"
		if linkUp {
			if rd.speed >= 2500 {
				status = "up-2.5g"
			} else {
				status = "up-1g"
			}
		}
		speed := rd.speed
		if !rd.speedOK {
			speed = 0
		}
		var speedPtr *int
		if linkUp && rd.speedOK {
			spd := speed
			speedPtr = &spd
		}
		var rxPtr, txPtr *float64
		if linkUp && ratesValid {
			rx, tx := rxMbps, txMbps
			rxPtr, txPtr = &rx, &tx
		}
		ports = append(ports, PortTelemetry{
			ID:         rd.name,
			WAN:        rd.name == wanPort,
			Status:     status,
			SpeedMbps:  speedPtr,
			Duplex:     rd.duplex,
			Driver:     rd.driver,
			Virtual:    rd.virtual,
			SingleArm:  wan.FallbackLAN && rd.name == wanPort,
			RxMbps:     rxPtr,
			TxMbps:     txPtr,
			CRCErrors:  rd.crc,
			RatesValid: ratesValid,
		})
		histSamples = append(histSamples, portSampleInput{
			ID:         rd.name,
			LinkUp:     linkUp,
			SpeedMbps:  speed,
			RxDelta:    rxDelta,
			TxDelta:    txDelta,
			RxValid:    rxDeltaValid,
			TxValid:    txDeltaValid,
			RxMbps:     rxMbps,
			TxMbps:     txMbps,
			RatesValid: ratesValid,
			CRCErrors:  rd.crc,
			CRCValid:   rd.crcOK,
		})
	}
	a.rates.mu.Unlock()

	a.cache.mu.Lock()
	a.cache.cachedPorts = ports
	a.cache.cachedWAN = wan
	a.cache.mu.Unlock()

	if a.sub.portHistory != nil {
		a.sub.portHistory.Record(now, histSamples)
	}
}

func isVirtualNetDriver(driver string) bool {
	switch strings.ToLower(strings.TrimSpace(driver)) {
	case "virtio_net", "vmxnet3", "hv_netvsc", "xen-netfront", "veth":
		return true
	default:
		return false
	}
}

func (a *Agent) readPorts() []PortTelemetry {
	a.cache.mu.RLock()
	out := append([]PortTelemetry(nil), a.cache.cachedPorts...)
	a.cache.mu.RUnlock()
	if len(out) == 0 {
		a.samplePortsNow()
		a.cache.mu.RLock()
		out = append([]PortTelemetry(nil), a.cache.cachedPorts...)
		a.cache.mu.RUnlock()
	}
	return out
}
