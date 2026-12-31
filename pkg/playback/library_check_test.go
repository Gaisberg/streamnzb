package playback

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"streamnzb/pkg/session"
	"streamnzb/pkg/usenet/nntp"
	"streamnzb/pkg/usenet/pool"
)

// takedownServer is a provider that has every article except those taken down.
type takedownServer struct {
	mu   sync.Mutex
	gone string // message id substring
}

func (s *takedownServer) takeDown(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gone = id
}

func (s *takedownServer) serve(c net.Conn) {
	defer c.Close()
	fmt.Fprint(c, "200 ready\r\n")
	for in := bufio.NewScanner(c); in.Scan(); {
		cmd := in.Text()
		s.mu.Lock()
		missing := s.gone != "" && strings.Contains(cmd, s.gone)
		s.mu.Unlock()
		switch {
		case strings.HasPrefix(cmd, "AUTHINFO"):
			fmt.Fprint(c, "281 ok\r\n")
		case strings.HasPrefix(cmd, "GROUP"):
			fmt.Fprint(c, "211 1 1 1 alt.test\r\n")
		case strings.HasPrefix(cmd, "STAT") && missing:
			fmt.Fprint(c, "430 No Such Article\r\n")
		case strings.HasPrefix(cmd, "STAT"):
			fmt.Fprint(c, "223 0 found\r\n")
		default:
			fmt.Fprint(c, "205 bye\r\n")
			return
		}
	}
}

func libraryCheckService(t *testing.T) (*Service, *takedownServer) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &takedownServer{}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go srv.serve(c)
		}
	}()
	addr := ln.Addr().(*net.TCPAddr)
	client := nntp.NewClientPool(addr.IP.String(), addr.Port, false, "user", "pass", 4)
	up, err := pool.NewPool(&pool.Config{Providers: []pool.ProviderConfig{{ID: "p", ClientPool: client}}})
	if err != nil {
		t.Fatal(err)
	}
	manager := session.NewManager(up, time.Minute)
	t.Cleanup(func() {
		manager.Shutdown()
		client.Shutdown()
		_ = ln.Close()
	})
	return &Service{Sessions: manager}, srv
}

// archiveNZB is a release of three RAR volumes, forty articles each.
func archiveNZB() []byte {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0"?><nzb xmlns="http://www.newzbin.com/DTD/2003/nzb">`)
	for vol := 1; vol <= 3; vol++ {
		fmt.Fprintf(&b, `<file poster="p" date="1" subject="&quot;movie.part%d.rar&quot; yEnc (1/40)"><groups><group>alt.test</group></groups><segments>`, vol)
		for seg := 1; seg <= 40; seg++ {
			fmt.Fprintf(&b, `<segment bytes="700000" number="%d">v%d-s%d-@x</segment>`, seg, vol, seg)
		}
		b.WriteString(`</segments></file>`)
	}
	b.WriteString(`</nzb>`)
	return []byte(b.String())
}

func TestVerifyLibraryNZB(t *testing.T) {
	check := func(t *testing.T, p *Service, every, want bool) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if got, err := p.VerifyLibraryNZB(ctx, archiveNZB(), nil, every); got != want || err != nil {
			t.Fatalf("everyArticle=%v: (%v, %v), want (%v, nil)", every, got, err, want)
		}
	}
	t.Run("a volume other than the first is gone, then back", func(t *testing.T) {
		p, srv := libraryCheckService(t)
		check(t, p, false, true)
		srv.takeDown("v3-")
		check(t, p, false, false)
		check(t, p, true, false)
		srv.takeDown("")
		check(t, p, true, true) // the remembered miss must not answer
	})
	t.Run("one article is gone", func(t *testing.T) {
		p, srv := libraryCheckService(t)
		srv.takeDown("v2-s23-")
		check(t, p, true, false)
	})
	t.Run("no answer is no verdict", func(t *testing.T) {
		p := &Service{Sessions: session.NewManager(nil, time.Minute)}
		t.Cleanup(p.Sessions.Shutdown)
		if _, err := p.VerifyLibraryNZB(context.Background(), archiveNZB(), nil, true); err == nil {
			t.Fatal("want an error without providers")
		}
	})
}
