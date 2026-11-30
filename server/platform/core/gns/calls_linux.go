//go:build (amd64 || arm64) && cgo

package gns

/*
#include "bridge/astra_gns.h"

#define CALL(name, fn, ...) ((__typeof__(&name))(fn))(__VA_ARGS__)

static int32_t net_listen(void *fn, const char *address, uint32_t capacity, int32_t direct, uintptr_t *result, uint16_t *port) {
	void *endpoint = 0;
	int32_t status = CALL(astra_net_listen, fn, address, capacity, direct, &endpoint, port);
	*result = (uintptr_t)endpoint;
	return status;
}
static int32_t net_connect(void *fn, const char *address, int32_t direct, uintptr_t *result, uint32_t *connection) {
	void *endpoint = 0;
	int32_t status = CALL(astra_net_connect, fn, address, direct, &endpoint, connection);
	*result = (uintptr_t)endpoint;
	return status;
}
static void net_destroy(void *fn, uintptr_t endpoint) { CALL(astra_net_destroy, fn, (void *)endpoint); }
static void net_pump(void *fn) { CALL(astra_net_pump, fn); }
static int32_t net_read(void *fn, uintptr_t endpoint, AstraNetEvent *event, void *buffer, uint32_t capacity) {
	return CALL(astra_net_read, fn, (void *)endpoint, event, buffer, capacity);
}
static int32_t net_send(void *fn, uintptr_t endpoint, uint32_t connection, const void *data, uint32_t size, int32_t reliable) {
	return CALL(astra_net_send, fn, (void *)endpoint, connection, data, size, reliable);
}
static int32_t net_configure_lanes(void *fn, uintptr_t endpoint, uint32_t connection) {
	return CALL(astra_net_configure_lanes, fn, (void *)endpoint, connection);
}
static int32_t net_send_lane(void *fn, uintptr_t endpoint, uint32_t connection, const void *data, uint32_t size, int32_t reliable, uint8_t lane) {
	return CALL(astra_net_send_lane, fn, (void *)endpoint, connection, data, size, reliable, lane);
}
static int32_t net_lane_status(void *fn, uintptr_t endpoint, uint32_t connection, AstraNetLaneStatus *lanes) {
	return CALL(astra_net_lane_status, fn, (void *)endpoint, connection, lanes);
}
static void net_close(void *fn, uintptr_t endpoint, uint32_t connection, int32_t linger) {
	CALL(astra_net_close, fn, (void *)endpoint, connection, linger);
}
static int32_t net_conditions(void *fn, uint32_t lag, uint32_t jitter, uint32_t loss) {
	return CALL(astra_net_test_conditions, fn, lag, jitter, loss);
}
static int32_t net_certificate_request(void *fn, void *buffer, uint32_t capacity, uint32_t *size) {
	return CALL(astra_net_certificate_request, fn, buffer, capacity, size);
}
static int32_t net_set_certificate(void *fn, const char *authority, const void *data, uint32_t size) {
	return CALL(astra_net_set_certificate, fn, authority, data, size);
}
static int32_t net_clear_credentials(void *fn) { return CALL(astra_net_clear_credentials, fn); }
*/
import "C"

import (
	"unsafe"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func (lib *Library) listenNative(address *byte, capacity int, direct int32, handle *uintptr, port *uint16) int32 {
	var result C.uintptr_t
	status := C.net_listen(lib.listen, (*C.char)(unsafe.Pointer(address)), C.uint32_t(capacity), C.int32_t(direct),
		&result, (*C.uint16_t)(port))
	*handle = uintptr(result)
	return int32(status)
}

func (lib *Library) connectNative(address *byte, direct int32, handle *uintptr, connection *netcode.Connection) int32 {
	var result C.uintptr_t
	status := C.net_connect(lib.connect, (*C.char)(unsafe.Pointer(address)), C.int32_t(direct), &result, (*C.uint32_t)(connection))
	*handle = uintptr(result)
	return int32(status)
}

func (lib *Library) destroyNative(handle uintptr) { C.net_destroy(lib.destroy, C.uintptr_t(handle)) }
func (lib *Library) pumpNative()                  { C.net_pump(lib.pump) }

func (lib *Library) readNative(handle uintptr, event *networkEvent, buffer []byte) int32 {
	return int32(C.net_read(lib.read, C.uintptr_t(handle), (*C.AstraNetEvent)(unsafe.Pointer(event)),
		unsafe.Pointer(unsafe.SliceData(buffer)), C.uint32_t(len(buffer))))
}

func (lib *Library) sendNative(handle uintptr, connection netcode.Connection, data []byte, reliable int32) int32 {
	return int32(C.net_send(lib.send, C.uintptr_t(handle), C.uint32_t(connection),
		unsafe.Pointer(unsafe.SliceData(data)), C.uint32_t(len(data)), C.int32_t(reliable)))
}

func (lib *Library) configureLanesNative(handle uintptr, connection netcode.Connection) int32 {
	return int32(C.net_configure_lanes(lib.configureLanes, C.uintptr_t(handle), C.uint32_t(connection)))
}

func (lib *Library) sendLaneNative(handle uintptr, connection netcode.Connection, data []byte, reliable int32, lane uint8) int32 {
	return int32(C.net_send_lane(lib.sendLane, C.uintptr_t(handle), C.uint32_t(connection),
		unsafe.Pointer(unsafe.SliceData(data)), C.uint32_t(len(data)), C.int32_t(reliable), C.uint8_t(lane)))
}

func (lib *Library) laneStatusNative(handle uintptr, connection netcode.Connection, lanes *[2]nativeLaneStatus) int32 {
	return int32(C.net_lane_status(lib.laneStatus, C.uintptr_t(handle), C.uint32_t(connection), (*C.AstraNetLaneStatus)(unsafe.Pointer(lanes))))
}

func (lib *Library) closeNative(handle uintptr, connection netcode.Connection, linger int32) {
	C.net_close(lib.closeConn, C.uintptr_t(handle), C.uint32_t(connection), C.int32_t(linger))
}

func (lib *Library) conditionsNative(lag, jitter, loss uint32) int32 {
	return int32(C.net_conditions(lib.conditions, C.uint32_t(lag), C.uint32_t(jitter), C.uint32_t(loss)))
}

func (lib *Library) certificateRequestNative(buffer []byte, length *uint32) int32 {
	return int32(C.net_certificate_request(lib.certificateRequest, unsafe.Pointer(unsafe.SliceData(buffer)),
		C.uint32_t(len(buffer)), (*C.uint32_t)(length)))
}

func (lib *Library) setCertificateNative(root *byte, certificate []byte) int32 {
	return int32(C.net_set_certificate(lib.setCertificate, (*C.char)(unsafe.Pointer(root)),
		unsafe.Pointer(unsafe.SliceData(certificate)), C.uint32_t(len(certificate))))
}

func (lib *Library) clearCredentialsNative() int32 {
	return int32(C.net_clear_credentials(lib.clearCredentials))
}
