package apis

import "testing"

func TestServerAddrToHostWildcard(t *testing.T) {
	for _, tc := range []struct{ addr, want string }{
		{"0.0.0.0:8090", "127.0.0.1:8090"},
		{"[::]:8090", "127.0.0.1:8090"},
		{":8090", "127.0.0.1:8090"},
		{"127.0.0.1:8090", "127.0.0.1:8090"},
		{"192.168.1.2:8090", "192.168.1.2:8090"},
	} {
		if got := serverAddrToHost(tc.addr); got != tc.want {
			t.Errorf("serverAddrToHost(%q) = %q, want %q", tc.addr, got, tc.want)
		}
	}
}
