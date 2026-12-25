// Bot stress test Bedrock. Hanya untuk server milik sendiri.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"math/rand"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-gl/mathgl/mgl32"

	"github.com/google/uuid"
	"github.com/sandertv/gophertunnel/minecraft"
	"github.com/sandertv/gophertunnel/minecraft/auth"
	"github.com/sandertv/gophertunnel/minecraft/protocol"
	"github.com/sandertv/gophertunnel/minecraft/protocol/login"
	"github.com/sandertv/gophertunnel/minecraft/protocol/packet"
	"golang.org/x/oauth2"
)

var (
	online atomic.Int32
	conns  sync.Map
)

// Login Xbox lewat kode device; token disimpan supaya cukup login sekali
func tokenSource(label string) (oauth2.TokenSource, error) {
	file := "token-" + label + ".json"
	token := new(oauth2.Token)
	data, err := os.ReadFile(file)
	if err == nil {
		err = json.Unmarshal(data, token)
	}
	if err == nil {
		token, err = auth.RefreshTokenSource(token).Token()
	}
	if err != nil {
		fmt.Printf("\n>>> Login akun untuk %s\n", label)
		if token, err = auth.RequestLiveToken(); err != nil {
			return nil, err
		}
	}
	data, err = json.Marshal(token)
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(file, data, 0600); err != nil {
		return nil, err
	}
	return auth.RefreshTokenSource(token), nil
}

// src nil = login tanpa akun Xbox
var (
	chunkRadius *int
	jumpRadius  *int
	jumpEvery   *time.Duration
	floodRate   *int
	cmds        *string
	cmdEvery    *time.Duration
)

func run(addr, name string, src oauth2.TokenSource) {
	dialer := minecraft.Dialer{TokenSource: src}
	if src == nil {
		dialer.IdentityData = login.IdentityData{DisplayName: name, Identity: uuid.NewString()}
	}
	conn, err := dialer.DialTimeout("raknet", addr, time.Minute)
	if err != nil {
		log.Printf("%s gagal connect: %v", name, err)
		return
	}
	conns.Store(name, conn)
	defer conns.Delete(name)
	defer conn.Close()

	if err := conn.DoSpawn(); err != nil {
		log.Printf("%s gagal spawn: %v", name, err)
		return
	}
	log.Printf("%s masuk (online: %d)", name, online.Add(1))
	defer online.Add(-1)

	// Minta radius chunk sebesar mungkin, biar server ngirim/ngegen area lebih luas
	if *chunkRadius > 0 {
		_ = conn.WritePacket(&packet.RequestChunkRadius{ChunkRadius: int32(*chunkRadius)})
	}

	// Teleport acak ke titik jauh biar server terus generate/load chunk baru
	if *jumpRadius > 0 {
		go func() {
			r := rand.New(rand.NewSource(time.Now().UnixNano()))
			for {
				time.Sleep(*jumpEvery)
				x := float32(r.Intn(2 * *jumpRadius) - *jumpRadius)
				z := float32(r.Intn(2 * *jumpRadius) - *jumpRadius)
				_ = conn.WritePacket(&packet.MovePlayer{
					EntityRuntimeID: conn.GameData().EntityRuntimeID,
					Position:        mgl32.Vec3{x, 150, z},
					Mode:            packet.MoveModeTeleport,
					OnGround:        true,
				})
			}
		}()
	}

	// Flood movement packet secepat mungkin, tanpa butuh izin apa pun
	if *floodRate > 0 {
		go func() {
			interval := time.Second / time.Duration(*floodRate)
			if interval <= 0 {
				interval = time.Millisecond
			}
			r := rand.New(rand.NewSource(time.Now().UnixNano()))
			var x, z float32
			for {
				x += float32(r.Float64()*0.2 - 0.1)
				z += float32(r.Float64()*0.2 - 0.1)
				_ = conn.WritePacket(&packet.MovePlayer{
					EntityRuntimeID: conn.GameData().EntityRuntimeID,
					Position:        mgl32.Vec3{x, 70, z},
					Mode:            packet.MoveModeNormal,
					OnGround:        true,
				})
				time.Sleep(interval)
			}
		}()
	}

	// Spam command (butuh akun ini jadi operator di server test)
	if *cmds != "" {
		list := strings.Split(*cmds, ",")
		go func() {
			for {
				for _, c := range list {
					_ = conn.WritePacket(&packet.CommandRequest{
						CommandLine:   c,
						CommandOrigin: protocol.CommandOrigin{Origin: protocol.CommandOriginPlayer, UUID: uuid.New()},
					})
					time.Sleep(*cmdEvery)
				}
			}
		}()
	}

	// Paket harus terus dibaca supaya koneksi tetap jalan
	for {
		if _, err := conn.ReadPacket(); err != nil {
			log.Printf("%s putus: %v", name, err)
			return
		}
	}
}

func main() {
	addr := flag.String("addr", "127.0.0.1:19132", "alamat Geyser (ip:port)")
	count := flag.Int("count", 2, "jumlah bot")
	delay := flag.Duration("delay", time.Second, "jeda antar bot")
	accounts := flag.String("accounts", "", "login Xbox: label akun dipisah koma, mis. akun1,akun2")
	chunkRadius = flag.Int("chunk-radius", 0, "minta radius chunk sebesar ini (0 = default server)")
	jumpRadius = flag.Int("jump-radius", 0, "teleport acak dalam radius blok ini (0 = nonaktif)")
	jumpEvery = flag.Duration("jump-every", 3*time.Second, "jeda antar teleport acak")
	cmds = flag.String("cmds", "", "command buat di-spam, dipisah koma (butuh bot jadi operator), mis. /summon zombie,/fill ~-5~-5~-5~5~5~5 air")
	cmdEvery = flag.Duration("cmd-every", 500*time.Millisecond, "jeda antar command")
	floodRate = flag.Int("flood", 0, "kirim sekian movement packet per detik, tanpa butuh izin/op (0 = nonaktif)")
	flag.Parse()

	// Login satu per satu dulu supaya kodenya tidak tertumpuk
	var names []string
	var sources []oauth2.TokenSource
	if *accounts != "" {
		for _, label := range strings.Split(*accounts, ",") {
			src, err := tokenSource(label)
			if err != nil {
				log.Fatalf("login %s gagal: %v", label, err)
			}
			names = append(names, label)
			sources = append(sources, src)
		}
	} else {
		for i := 1; i <= *count; i++ {
			names = append(names, fmt.Sprintf("Bot%d", i))
			sources = append(sources, nil)
		}
	}

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt)

	go func() {
		for i, name := range names {
			go run(*addr, name, sources[i])
			time.Sleep(*delay)
		}
	}()

	<-stop
	conns.Range(func(_, c any) bool {
		c.(*minecraft.Conn).Close()
		return true
	})
}
