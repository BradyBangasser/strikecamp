package relay

import (
	"bufio"
	"net"
	"testing"
)

func TestParse(t *testing.T) {
	if p, err := Parse("camp-x-staging", "8080,3000"); err != nil || len(p) != 2 || p[1] != 3000 {
		t.Fatalf("%v %v", p, err)
	}
	for _, bad := range [][2]string{{"", "80"}, {"a:b", "80"}, {"x", "0"}, {"x", "70000"}, {"x", "80,y"}} {
		if _, err := Parse(bad[0], bad[1]); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestForward(t *testing.T) {
	echo, _ := net.Listen("tcp", "127.0.0.1:0")
	defer echo.Close()
	go func() {
		c, _ := echo.Accept()
		line, _ := bufio.NewReader(c).ReadString('\n')
		c.Write([]byte("echo:" + line))
		c.Close()
	}()
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	defer ln.Close()
	go Forward(ln, echo.Addr().String())
	c, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	c.Write([]byte("hi\n"))
	got, _ := bufio.NewReader(c).ReadString('\n')
	if got != "echo:hi\n" {
		t.Errorf("got %q", got)
	}
}
