package osdmap_test

import (
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"

	"github.com/JSYoo5B/ceph-crush-go/osdmap"
	"github.com/JSYoo5B/ceph-crush-go/placement"
)

// readMap returns a map file and the identity stored in it. A client receives
// the identity together with the bytes and passes that instead.
//
// The files are epochs 185 to 187 of integration/testdata/osdmap/tentacle,
// recorded by the gen.sh beside it from a stock Tentacle v20.2.4 cluster.
// osd.2 is down in epoch 185 and out from 186.
func readMap(name string) ([]byte, osdmap.Identity) {
	data, err := os.ReadFile(filepath.Join("testdata", "tentacle", name))
	if err != nil {
		log.Fatal(err)
	}
	id, err := osdmap.Inspect(data)
	if err != nil {
		log.Fatal(err)
	}
	return data, id
}

func readSnapshot(name string) *osdmap.Snapshot {
	s, err := osdmap.Decode(readMap(name))
	if err != nil {
		log.Fatal(err)
	}
	return s
}

// Two stored maps show which PGs of a pool are served differently. No cluster
// is needed.
func Example_compareEpochs() {
	before, after := readSnapshot("full-185.bin"), readSnapshot("full-186.bin")

	pool, ok := before.PoolByName("ec")
	if !ok {
		log.Fatal("no such pool")
	}
	// The pool kept its PG count between these epochs. Compare that first if
	// a split or merge is possible.
	for seed := range pool.PGNum {
		pg := placement.PG{Pool: pool.ID, Seed: seed}
		was, err := before.Placement().Map(pg)
		if err != nil {
			log.Fatal(err)
		}
		is, err := after.Placement().Map(pg)
		if err != nil {
			log.Fatal(err)
		}
		if !slices.Equal(was.Acting, is.Acting) {
			fmt.Printf("%d.%x: %s -> %s\n", pg.Pool, pg.Seed, shards(was.Acting), shards(is.Acting))
		}
	}
	// Output:
	// 4.1: [1 - 4] -> [1 3 4]
	// 4.3: [1 4 -] -> [1 4 3]
	// 4.5: [- 4 0] -> [3 4 0]
	// 4.6: [- 4 0] -> [3 4 0]
}

// shards prints an erasure-coded set, in which NoOSD marks a missing shard.
func shards(set []placement.OSD) string {
	out := make([]string, len(set))
	for i, osd := range set {
		out[i] = "-"
		if osd != placement.NoOSD {
			out[i] = fmt.Sprint(osd)
		}
	}
	return fmt.Sprint(out)
}

// A client looks up where to send a request and replaces its snapshot when an
// update arrives. Everything about one request comes from one snapshot.
func ExampleSnapshot_Apply() {
	current := readSnapshot("full-185.bin")
	printTarget(current, "ec", "photo-3")

	// Updates can arrive late, early or more than once.
	for _, name := range []string{"inc-187.bin", "inc-186.bin", "inc-186.bin"} {
		data, id := readMap(name)
		next, err := current.Apply(data, id)
		switch {
		case err == nil:
			current = next // requests on the old snapshot can finish
			fmt.Println("now at epoch", id.Epoch)
			printTarget(current, "ec", "photo-3")
		case errors.Is(err, osdmap.ErrStale):
			fmt.Println("ignore epoch", id.Epoch)
		case errors.Is(err, osdmap.ErrGap):
			fmt.Println("epoch", id.Epoch, "needs", current.Identity().Epoch+1, "first")
		default:
			log.Fatal(err)
		}
	}
	// Output:
	// photo-3 in PG 4.5: osd.4 shard 1 at 127.0.0.1:6834
	// epoch 187 needs 186 first
	// now at epoch 186
	// photo-3 in PG 4.5: osd.3 shard 0 at 127.0.0.1:6826
	// ignore epoch 186
}

// printTarget resolves an object to the acting primary, its shard and its
// msgr2 address.
func printTarget(s *osdmap.Snapshot, poolName, object string) {
	pool, ok := s.PoolByName(poolName)
	if !ok {
		log.Fatal("no such pool")
	}
	pg, err := s.Placement().ObjectToPG(placement.Locator{Pool: pool.ID}, object)
	if err != nil {
		log.Fatal(err)
	}
	m, err := s.Placement().Map(pg)
	if err != nil {
		log.Fatal(err)
	}
	if m.ActingPrimary == placement.NoOSD {
		fmt.Println(object, "has no primary in epoch", m.Epoch)
		return
	}
	primary, _ := s.OSD(m.ActingPrimary)
	i := slices.IndexFunc(primary.Addrs, func(a osdmap.Addr) bool { return a.Type == osdmap.AddrMsgr2 })
	if i < 0 {
		log.Fatalf("osd.%d has no msgr2 address", m.ActingPrimary)
	}
	fmt.Printf("%s in PG %d.%x: osd.%d shard %d at %v\n",
		object, pg.Pool, pg.Seed, m.ActingPrimary, m.PrimaryShard, primary.Addrs[i].AddrPort)
}
