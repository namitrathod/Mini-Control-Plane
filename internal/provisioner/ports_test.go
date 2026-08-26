package provisioner

import "testing"

func TestPortPoolAllocateAndRelease(t *testing.T) {
	p := NewPortPool(20000, 20002)

	a, err := p.Allocate("t1")
	if err != nil {
		t.Fatal(err)
	}
	b, err := p.Allocate("t1")
	if err != nil {
		t.Fatal(err)
	}
	c, err := p.Allocate("t2")
	if err != nil {
		t.Fatal(err)
	}
	if a == b || b == c || a == c {
		t.Fatalf("ports not unique: %d %d %d", a, b, c)
	}

	if _, err := p.Allocate("t3"); err == nil {
		t.Fatal("expected pool exhaustion")
	}

	p.Release(b)
	d, err := p.Allocate("t3")
	if err != nil {
		t.Fatal(err)
	}
	if d != b {
		t.Fatalf("expected reclaimed port %d, got %d", b, d)
	}

	p.ReleaseTenant("t1")
	e, err := p.Allocate("t4")
	if err != nil {
		t.Fatal(err)
	}
	if e != a {
		t.Fatalf("expected tenant release to free %d, got %d", a, e)
	}
}

func TestPortPoolReserve(t *testing.T) {
	p := NewPortPool(10, 12)
	p.Reserve(10, "existing")
	got, err := p.Allocate("new")
	if err != nil {
		t.Fatal(err)
	}
	if got == 10 {
		t.Fatal("reserved port was reused")
	}
}
