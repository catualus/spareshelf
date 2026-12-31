package power

import "testing"

func TestHoldsNest(t *testing.T) {
	a := Hold("test a")
	b := Hold("test b")
	a()
	a() // releasing twice is harmless
	if !Held() {
		t.Fatal("released while b still held it")
	}
	b()
	if Held() {
		t.Fatal("still held after every hold was released")
	}
}
