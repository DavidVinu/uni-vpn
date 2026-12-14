#ifndef UNI_VPN_SHIM_H
#define UNI_VPN_SHIM_H

#include <stddef.h>
#include <stdint.h>
#ifdef _WIN32
#include <winsock2.h> /* openconnect.h uses SOCKET */
#endif
#include <openconnect.h>

/* One libopenconnect session and what the openconnect program would have read from its
 * command line and stdin. */
struct uni_vpn {
	struct openconnect_info *vpninfo;
	uintptr_t handle; /* cgo.Handle of the Go session */
	char *user;
	char *authgroup;
	char *password;	 /* the first stdin line, taken by the first password field */
	char *queued;	 /* the second stdin line, taken by the next prompt */
	int authgroup_set;
	int last_form_empty;
	/* Where the library's own certificate check is expected to fail (iOS), its "Server
	 * certificate verify failed" waits here until trust has decided. */
	int (*trust)(struct openconnect_info *vpninfo, const char *host);
	char *cert_line;
};

struct uni_vpn *uni_vpn_new(uintptr_t handle, const char *useragent, const char *user,
			    const char *authgroup, const char *password, const char *queued,
			    int no_external_auth);
void uni_vpn_free(struct uni_vpn *u);
int uni_vpn_ip_info(struct uni_vpn *u, char *addr, int addrlen, char *dns, int dnslen, int *mtu);
int uni_vpn_write_cmd(intptr_t fd, char cmd);
intptr_t uni_vpn_setup_cmd_pipe(struct openconnect_info *vpninfo);
int uni_vpn_setup_tun(struct openconnect_info *vpninfo, intptr_t tun);

/* Tests on Linux: a trust store that accepts (1) or refuses (2) every server. */
void uni_vpn_test_trust(struct uni_vpn *u, int accept);
const char *uni_vpn_last_trust_host(void);
/* 1 when built to call uni_vpn_set_login, which the library must have then. */
int uni_vpn_sets_login(void);

/* Defined on iOS (trust_ios.c): 0 when the phone's trust store accepts the server's chain;
 * uni_vpn_trust_add adds a DER certificate it may use to link that chain to a root. */
int uni_vpn_trust(struct openconnect_info *vpninfo, const char *host);
void uni_vpn_trust_add(const void *der, size_t len);

#endif
