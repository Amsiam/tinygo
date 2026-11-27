// mapcache: a map-heavy cache with churn. Mixed gets, inserts of variably sized
// values and deletes, with a bounded number of live entries.
package main

import "gcbench/probe"

type rng uint64

func (r *rng) next() uint32 {
	x := uint64(*r)
	x ^= x << 13
	x ^= x >> 7
	x ^= x << 17
	*r = rng(x)
	return uint32(x >> 16)
}

func main() {
	probe.Run("mapcache", func() int {
		const capacity = 50000
		r := rng(88172645463325252)
		m := make(map[uint32][]byte)
		ring := make([]uint32, capacity)
		pos, hits := 0, 0
		for i := 0; i < 10000000; i++ {
			k := r.next() % 200000
			switch op := r.next() % 10; {
			case op < 7:
				if v, ok := m[k]; ok {
					hits += int(v[0])
				}
			case op < 9:
				if _, ok := m[k]; !ok {
					if len(m) >= capacity {
						delete(m, ring[pos])
					}
					ring[pos] = k
					pos = (pos + 1) % capacity
				}
				v := make([]byte, 64+r.next()%448)
				v[0] = byte(k)
				m[k] = v
			default:
				delete(m, k)
			}
		}
		return hits + len(m)
	})
}
