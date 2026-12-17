package localpeer

import (
	"fmt"
	"net"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// A backlog of other users' lookups must leave a free slot usable.
func TestRefusingAFloodDoesNotHoldUpThisUser(t *testing.T) {
	needsKernel(t)
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	others := net.IPv4(127, 0, 0, 2)
	started := make(chan struct{}, checksAtOnce)
	release := make(chan struct{}, 1)
	guarded := guard(ln, me(), false, func(conn net.Conn) (uint32, bool) {
		uid, ok := PeerUID(conn)
		if conn.RemoteAddr().(*net.TCPAddr).IP.Equal(others) {
			started <- struct{}{}
			<-release
			return uid + 1, ok
		}
		return uid, ok
	})
	defer guarded.Close()
	defer close(release)
	accepted := make(chan net.Conn, 1)
	go func() {
		conn, _ := guarded.Accept()
		accepted <- conn
	}()

	// Fill every slot, then let one refusal free a slot for our own connection.
	dialer := net.Dialer{LocalAddr: &net.TCPAddr{IP: others}}
	for range checksAtOnce {
		conn, err := dialer.Dial("tcp4", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
	}
	deadlock := time.After(30 * time.Second)
	for range checksAtOnce {
		select {
		case <-started:
		case <-deadlock:
			t.Fatal("the lookups did not run concurrently")
		}
	}
	mine, err := net.Dial("tcp4", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer mine.Close()
	release <- struct{}{}
	var got net.Conn
	select {
	case got = <-accepted:
	case <-deadlock:
		t.Fatal("the refusal did not free a slot for this user's connection")
	}
	if got == nil {
		t.Fatal("the listener stopped before accepting this user's connection")
	}
	defer got.Close()
	if got.RemoteAddr().String() != mine.LocalAddr().String() {
		t.Fatal("the listener accepted another user's connection")
	}
}

// A socket bound to the loopback interface takes this computer's local
// connections like any other. It must be found: an unseen listener would
// pass for nobody's, and its clients would be dropped.
func TestSocketsBoundToTheLoopbackInterfaceAreFound(t *testing.T) {
	needsKernel(t)
	bound := func(_, _ string, c syscall.RawConn) error {
		var bindErr error
		if err := c.Control(func(fd uintptr) { bindErr = unix.BindToDevice(int(fd), "lo") }); err != nil {
			return err
		}
		return bindErr
	}
	ln, err := (&net.ListenConfig{Control: bound}).Listen(t.Context(), "tcp4", "127.0.0.1:0")
	if err != nil {
		t.Skipf("this kernel does not let a program bind to the loopback interface: %v", err)
	}
	defer ln.Close()
	addr := ln.Addr().(*net.TCPAddr)
	if uid, ok := ListenerUID(addr); !ok || uid != me() {
		t.Fatalf("a listener bound to the loopback interface is not found: %d %v", uid, ok)
	}
	// A plain client reaches it, and both ends are found.
	client, err := net.Dial("tcp4", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	server, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	if uid, ok := PeerUID(server); !ok || uid != me() {
		t.Fatalf("its client: %d %v", uid, ok)
	}
	if uid, ok := PeerUID(client); !ok || uid != me() {
		t.Fatalf("its accepted end, asked from the client: %d %v", uid, ok)
	}
	// A client bound to the interface, connecting to an ordinary listener.
	plain, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer plain.Close()
	loClient, err := (&net.Dialer{Control: bound}).Dial("tcp4", plain.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer loClient.Close()
	accepted, err := plain.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer accepted.Close()
	if uid, ok := PeerUID(accepted); !ok || uid != me() {
		t.Fatalf("a client bound to the loopback interface: %d %v", uid, ok)
	}
}

// Only a moment without memory, descriptors or an answer in time passes; any
// other error asking the kernel means it takes no such questions, which turns
// the check off rather than refuse every connection.
func TestNetlinkFailuresAreClassified(t *testing.T) {
	for err, want := range map[error]error{
		unix.EAGAIN: errTransient, unix.EINTR: errTransient, unix.ENOBUFS: errTransient, unix.ENOMEM: errTransient,
		unix.EMFILE: errTransient, unix.ENFILE: errTransient,
		unix.EOPNOTSUPP: errUnsupported, unix.ENOSYS: errUnsupported, unix.EPROTONOSUPPORT: errUnsupported,
		unix.ECONNREFUSED: errUnsupported, unix.EACCES: errUnsupported, unix.EPERM: errUnsupported, unix.EINVAL: errUnsupported,
	} {
		if got := netlinkFailure(err); got != want {
			t.Errorf("%v: %v, want %v", err, got, want)
		}
	}
}

// describeLookup says what the kernel answers about the other end of conn.
func describeLookup(conn net.Conn) string {
	local, _ := conn.LocalAddr().(*net.TCPAddr)
	remote, _ := conn.RemoteAddr().(*net.TCPAddr)
	found, err := kernelQuery(remote, local)
	return fmt.Sprintf("kernel: %+v, %v; still connected here: %v", found, err, stillConnected(conn))
}
