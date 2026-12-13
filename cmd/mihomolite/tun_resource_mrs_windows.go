package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"math/bits"
	"net/netip"
	"strings"
	"unicode/utf8"

	"github.com/klauspost/compress/zstd"
)

const tunMRSMaxDecoded = 128 << 20

// validateTunMRS validates the complete pinned upstream MRSv1 representation,
// including all lengths before allocation and all LOUDS references before use.
// The returned core payload stays compressed; no untrusted binary parser runs
// before this check, and the helper repeats it on the received bytes.
func validateTunMRS(ctx context.Context, behavior string, data []byte) error {
	if len(data) == 0 || len(data) > tunBundleMaxResource {
		return errTunResourceBundle
	}
	want := byte(0)
	switch behavior {
	case "domain":
		want = 0
	case "ipcidr":
		want = 1
	default:
		return errTunResourceBundle
	}
	dec, e := zstd.NewReader(bytes.NewReader(data), zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(tunMRSMaxDecoded), zstd.WithDecoderMaxWindow(tunMRSMaxDecoded), zstd.WithDecodeBuffersBelow(0))
	if e != nil {
		return errTunResourceBundle
	}
	defer dec.Close()
	// Streaming plus a +1 sentinel bounds both unknown-size frames and joined
	// frames. MaxMemory independently bounds zstd's declared window allocation.
	raw, e := io.ReadAll(io.LimitReader(dec, tunMRSMaxDecoded+1))
	if e != nil || len(raw) > tunMRSMaxDecoded || ctx.Err() != nil {
		return errTunResourceBundle
	}
	r := bytes.NewReader(raw)
	header := make([]byte, 5)
	if _, e = io.ReadFull(r, header); e != nil || !bytes.Equal(header[:4], []byte{'M', 'R', 'S', 1}) || header[4] != want {
		return errTunResourceBundle
	}
	count, ok := tunMRSLength(r, tunBundleMaxEntries)
	if !ok || count < 1 {
		return errTunResourceBundle
	}
	// Reserved extension data has no current semantics. Fail closed on nonzero
	// lengths instead of allowing future extensions to change validated meaning.
	extra, ok := tunMRSLength(r, 0)
	if !ok || extra != 0 {
		return errTunResourceBundle
	}
	version, e := r.ReadByte()
	if e != nil || version != 1 {
		return errTunResourceBundle
	}
	if want == 0 {
		e = tunMRSDomain(ctx, r, count)
	} else {
		e = tunMRSIP(r, count)
	}
	if e != nil || r.Len() != 0 {
		return errTunResourceBundle
	}
	return nil
}

func tunMRSLength(r *bytes.Reader, max int) (int, bool) {
	var n int64
	if binary.Read(r, binary.BigEndian, &n) != nil || n < 0 || n > int64(max) {
		return 0, false
	}
	return int(n), true
}

func tunMRSWords(r *bytes.Reader, max int) ([]uint64, bool) {
	n, ok := tunMRSLength(r, max)
	if !ok || n < 1 || n > r.Len()/8 {
		return nil, false
	}
	out := make([]uint64, n)
	for i := range out {
		if binary.Read(r, binary.BigEndian, &out[i]) != nil {
			return nil, false
		}
	}
	return out, true
}

func tunMRSBit(words []uint64, i int) bool {
	return i >= 0 && i/64 < len(words) && (words[i/64]&(uint64(1)<<uint(i%64))) != 0
}
func tunMRSPadding(words []uint64, used int) bool {
	if used < 1 || len(words) != (used+63)/64 {
		return false
	}
	if used%64 != 0 && words[len(words)-1]>>uint(used%64) != 0 {
		return false
	}
	return true
}

func tunMRSDomain(ctx context.Context, r *bytes.Reader, count int) error {
	const maxNodes = 8 << 20
	leaves, ok := tunMRSWords(r, (maxNodes+63)/64)
	if !ok {
		return errTunResourceBundle
	}
	bitmap, ok := tunMRSWords(r, (2*maxNodes+63)/64)
	if !ok {
		return errTunResourceBundle
	}
	n, ok := tunMRSLength(r, maxNodes-1)
	if !ok || n < 1 || n > r.Len() {
		return errTunResourceBundle
	}
	labels := make([]byte, n)
	if _, e := io.ReadFull(r, labels); e != nil {
		return errTunResourceBundle
	}
	nodes := n + 1
	if !tunMRSPadding(bitmap, 2*nodes-1) || len(leaves) > (nodes+63)/64 || tunMRSBit(leaves, 0) {
		return errTunResourceBundle
	}
	// Leaves are a shortened bit vector in upstream: its final word must contain
	// the final terminal, and bits outside the number of nodes must be zero.
	if leaves[len(leaves)-1] == 0 {
		return errTunResourceBundle
	}
	if nodes%64 != 0 && len(leaves) == (nodes+63)/64 && leaves[len(leaves)-1]>>uint(nodes%64) != 0 {
		return errTunResourceBundle
	}
	terminals := 0
	for _, word := range leaves {
		terminals += bits.OnesCount64(word)
	}
	// '+' suffix syntax expands one original rule to up to two terminals; duplicate
	// input rules may make count larger than the terminal count.
	if terminals < 1 || terminals > 2*count {
		return errTunResourceBundle
	}
	parents := make([]int32, nodes)
	depths := make([]uint16, nodes)
	position, edge, visited, work := 0, 0, 0, 0
	for node := 0; node < nodes; node++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if node > edge {
			return errTunResourceBundle
		} // unreachable node / early queue exhaustion
		start := edge
		previous := -1
		for position < 2*nodes-1 && !tunMRSBit(bitmap, position) {
			if edge >= n || int(labels[edge]) <= previous {
				return errTunResourceBundle
			}
			previous = int(labels[edge])
			child := edge + 1
			parents[child] = int32(node)
			depths[child] = depths[node] + 1
			if depths[child] > 1024 {
				return errTunResourceBundle
			}
			edge++
			position++
		}
		if position >= 2*nodes-1 {
			return errTunResourceBundle
		}
		position++
		visited++
		terminal := tunMRSBit(leaves, node)
		if start == edge && !terminal {
			return errTunResourceBundle
		}
		if terminal {
			path := make([]byte, 0, int(depths[node]))
			for cur := node; cur > 0; cur = int(parents[cur]) {
				path = append(path, labels[cur-1])
			}
			// The path was traversed child->root: reverse bytes to recover the stored
			// reversed UTF-8 key, then reverse runes as upstream utils.Reverse does.
			for a, b := 0, len(path)-1; a < b; a, b = a+1, b-1 {
				path[a], path[b] = path[b], path[a]
			}
			if !utf8.Valid(path) {
				return errTunResourceBundle
			}
			// The internal suffix wildcard is only valid after a separator.
			if path[len(path)-1] == '+' && (len(path) < 2 || path[len(path)-2] != '.') {
				return errTunResourceBundle
			}
			key := strings.TrimSuffix(string(path), "+")
			runes := []rune(key)
			for a, b := 0, len(runes)-1; a < b; a, b = a+1, b-1 {
				runes[a], runes[b] = runes[b], runes[a]
			}
			domain := string(runes)
			if !tunBundleDomain(domain) {
				return errTunResourceBundle
			}
			work += len(path)
			if work > tunMRSMaxDecoded {
				return errTunResourceBundle
			}
		}
	}
	if edge != n || visited != nodes || position != 2*nodes-1 {
		return errTunResourceBundle
	}
	return nil
}

func tunMRSIP(r *bytes.Reader, count int) error {
	n, ok := tunMRSLength(r, tunBundleMaxEntries)
	if !ok || n < 1 || n > count || n > r.Len()/32 {
		return errTunResourceBundle
	}
	var previous netip.Addr
	for i := 0; i < n; i++ {
		var from, to [16]byte
		if _, e := io.ReadFull(r, from[:]); e != nil {
			return errTunResourceBundle
		}
		if _, e := io.ReadFull(r, to[:]); e != nil {
			return errTunResourceBundle
		}
		a, b := netip.AddrFrom16(from).Unmap(), netip.AddrFrom16(to).Unmap()
		if a.Is4() != b.Is4() || a.Compare(b) > 0 {
			return errTunResourceBundle
		}
		if i > 0 {
			if previous.Compare(a) >= 0 {
				return errTunResourceBundle
			}
			if previous.Is4() == a.Is4() && previous.Next() == a {
				return errTunResourceBundle
			}
		}
		previous = b
	}
	return nil
}
