package integrity_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/inode64/fsledger/internal/config"
	"github.com/inode64/fsledger/internal/integrity"
)

const hashSHA256 = "sha256"

//nolint:gocognit // One scanner must survive cancellations, algorithm changes and successive file versions.
func TestScannerReusesHashStateSafely(t *testing.T) {
	t.Parallel()

	scanner := integrity.NewScanner(1, 2)
	path := filepath.Join(t.TempDir(), "file")

	for _, algorithm := range []string{hashSHA256, hashSHA256, "blake3", "xxhash64", hashSHA256} {
		for _, content := range []string{"first observation", "", "replacement"} {
			err := os.WriteFile(path, []byte(content), 0o600)
			if err != nil {
				t.Fatal(err)
			}

			cancelled, cancel := context.WithCancel(t.Context())
			cancel()

			_, err = scanner.Observe(cancelled, path, algorithm, true, nil)
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("cancelled observation: %v", err)
			}

			record, err := scanner.Observe(t.Context(), path, algorithm, true, nil)
			if err != nil {
				t.Fatal(err)
			}

			fresh, err := integrity.NewScanner(1, 2).Observe(t.Context(), path, algorithm, true, nil)
			if err != nil {
				t.Fatal(err)
			}

			if record.Hash != fresh.Hash || record.Algorithm != algorithm {
				t.Fatalf("stale hash state for %s and %q", algorithm, content)
			}
		}
	}
}

func BenchmarkObserve(b *testing.B) {
	path := filepath.Join(b.TempDir(), "file")

	err := os.WriteFile(path, make([]byte, 4096), 0o600)
	if err != nil {
		b.Fatal(err)
	}

	scanner := integrity.NewScanner(1, 2)

	b.ReportAllocs()
	b.ResetTimer()

	for b.Loop() {
		_, err = scanner.Observe(b.Context(), path, "sha256", true, nil)
		if err != nil {
			b.Fatal(err)
		}
	}
}

// Each configured name selects its own algorithm: a swapped mapping would silently change every recorded hash.
// The vectors are the published digests of "abc".
func TestHasherMatchesPublishedDigests(t *testing.T) {
	t.Parallel()

	for algorithm, want := range map[string]string{
		config.HashSHA256: "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad",
		config.HashSHA512: "ddaf35a193617abacc417349ae20413112e6fa4e89a97ea20a9eeee64b55d39a" +
			"2192992a274fc1a836ba3c23a3feebbd454d4423643ce80e2a9ac94fa54ca49f",
		config.HashSHA512256: "53048e2681941ef99b2e29b76b4c7dabe4c2d0c634fc6d46e0e2f13107e7af23",
		config.HashSHA3256:   "3a985da74fe225b2045c172d6bd390bd855f086e3e9d525b46bfe24511431532",
		config.HashSHA3512: "b751850b1a57168a5693cd924b6b096e08f621827444f70d884f5d0240d2712e" +
			"10e116e9192af3c91a7ec57647e3934057340b4cf408d5a56592f8274eec53f0",
		config.HashBLAKE3:   "6437b3ac38465133ffb63b75273a8db548c558465d79db03fd359c6cd5bd9d85",
		config.HashXXHash64: "44bc2cf5ad770999",
	} {
		digest, err := integrity.Hasher(algorithm)
		if err != nil {
			t.Fatal(algorithm, err)
		}

		_, err = digest.Write([]byte("abc"))
		if err != nil {
			t.Fatal(algorithm, err)
		}

		if got := hex.EncodeToString(digest.Sum(nil)); got != want {
			t.Errorf("%s: got %s, want %s", algorithm, got, want)
		}
	}

	_, err := integrity.Hasher("md5")
	if err == nil {
		t.Fatal("an unsupported algorithm was accepted")
	}
}

func BenchmarkHashes(b *testing.B) {
	for _, algorithm := range []string{"sha256", "blake3", "xxhash64"} {
		b.Run(algorithm, func(b *testing.B) {
			data := make([]byte, 1<<20)

			_, err := rand.Read(data)
			if err != nil {
				b.Fatal(err)
			}

			digest, err := integrity.Hasher(algorithm)
			if err != nil {
				b.Fatal(err)
			}

			b.SetBytes(int64(len(data)))
			b.ReportAllocs()
			b.ResetTimer()

			for b.Loop() {
				digest.Reset()

				_, err = digest.Write(data)
				if err != nil {
					b.Fatal(err)
				}

				_ = digest.Sum(nil)
			}
		})
	}
}
