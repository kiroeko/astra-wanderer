//go:build amd64

package gns

import (
	"unsafe"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func (lib *Library) listenNative(address *byte, capacity int, direct int32, handle *uintptr, port *uint16) int32 {
	status, _, _ := lib.listen.Call(uintptr(unsafe.Pointer(address)), uintptr(capacity), uintptr(direct),
		uintptr(unsafe.Pointer(handle)), uintptr(unsafe.Pointer(port)))
	return int32(status)
}

func (lib *Library) connectNative(address *byte, direct int32, handle *uintptr, connection *netcode.Connection) int32 {
	status, _, _ := lib.connect.Call(uintptr(unsafe.Pointer(address)), uintptr(direct),
		uintptr(unsafe.Pointer(handle)), uintptr(unsafe.Pointer(connection)))
	return int32(status)
}

func (lib *Library) destroyNative(handle uintptr) { lib.destroy.Call(handle) }
func (lib *Library) pumpNative()                  { lib.pump.Call() }

func (lib *Library) readNative(handle uintptr, event *networkEvent, buffer []byte) int32 {
	status, _, _ := lib.read.Call(handle, uintptr(unsafe.Pointer(event)),
		uintptr(unsafe.Pointer(unsafe.SliceData(buffer))), uintptr(len(buffer)))
	return int32(status)
}

func (lib *Library) sendNative(handle uintptr, connection netcode.Connection, data []byte, reliable int32) int32 {
	status, _, _ := lib.send.Call(handle, uintptr(connection), uintptr(unsafe.Pointer(unsafe.SliceData(data))), uintptr(len(data)), uintptr(reliable))
	return int32(status)
}

func (lib *Library) configureLanesNative(handle uintptr, connection netcode.Connection) int32 {
	status, _, _ := lib.configureLanes.Call(handle, uintptr(connection))
	return int32(status)
}

func (lib *Library) sendLaneNative(handle uintptr, connection netcode.Connection, data []byte, reliable int32, lane uint8) int32 {
	status, _, _ := lib.sendLane.Call(handle, uintptr(connection), uintptr(unsafe.Pointer(unsafe.SliceData(data))),
		uintptr(len(data)), uintptr(reliable), uintptr(lane))
	return int32(status)
}

func (lib *Library) laneStatusNative(handle uintptr, connection netcode.Connection, lanes *[2]nativeLaneStatus) int32 {
	status, _, _ := lib.laneStatus.Call(handle, uintptr(connection), uintptr(unsafe.Pointer(lanes)))
	return int32(status)
}

func (lib *Library) closeNative(handle uintptr, connection netcode.Connection, linger int32) {
	lib.closeConn.Call(handle, uintptr(connection), uintptr(linger))
}

func (lib *Library) conditionsNative(lag, jitter, loss uint32) int32 {
	status, _, _ := lib.conditions.Call(uintptr(lag), uintptr(jitter), uintptr(loss))
	return int32(status)
}

func (lib *Library) certificateRequestNative(buffer []byte, length *uint32) int32 {
	status, _, _ := lib.certificateRequest.Call(uintptr(unsafe.Pointer(unsafe.SliceData(buffer))),
		uintptr(len(buffer)), uintptr(unsafe.Pointer(length)))
	return int32(status)
}

func (lib *Library) setCertificateNative(root *byte, certificate []byte) int32 {
	status, _, _ := lib.setCertificate.Call(uintptr(unsafe.Pointer(root)),
		uintptr(unsafe.Pointer(unsafe.SliceData(certificate))), uintptr(len(certificate)))
	return int32(status)
}

func (lib *Library) clearCredentialsNative() int32 {
	status, _, _ := lib.clearCredentials.Call()
	return int32(status)
}
