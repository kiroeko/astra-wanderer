package backend

import (
	"fmt"
	"io"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func writeSendMetrics(w io.Writer, m netcode.SendMetrics) {
	fmt.Fprintln(w, "# TYPE astra_send_payload_bytes_total counter")
	fmt.Fprintf(w, "astra_send_payload_bytes_total{class=\"control\"} %d\n"+
		"astra_send_payload_bytes_total{class=\"state\"} %d\n"+
		"astra_send_payload_bytes_total{class=\"realtime\"} %d\n", m.ControlBytes, m.StateBytes, m.RealtimeBytes)
	fmt.Fprintln(w, "# TYPE astra_send_state_deferrals_total counter")
	fmt.Fprintf(w, "astra_send_state_deferrals_total{cause=\"budget\"} %d\n"+
		"astra_send_state_deferrals_total{cause=\"native_queue\"} %d\n", m.StateBudgetWaits, m.NativeStateWaits)
	fmt.Fprintln(w, "# TYPE astra_send_realtime_skips_total counter")
	fmt.Fprintf(w, "astra_send_realtime_skips_total %d\n", m.RealtimeSkips)
	fmt.Fprintln(w, "# TYPE astra_send_native_refusals_total counter")
	fmt.Fprintf(w, "astra_send_native_refusals_total %d\n", m.NativeRefusals)
	fmt.Fprintln(w, "# TYPE astra_send_welcome_ack_total counter")
	fmt.Fprintf(w, "astra_send_welcome_ack_total{result=\"accepted\"} %d\n"+
		"astra_send_welcome_ack_total{result=\"timeout\"} %d\n", m.WelcomeAcks, m.WelcomeAckTimeouts)
	fmt.Fprintln(w, "# TYPE astra_send_native_pending_peak_bytes gauge")
	fmt.Fprintf(w, "astra_send_native_pending_peak_bytes{lane=\"control\"} %d\n"+
		"astra_send_native_pending_peak_bytes{lane=\"state\"} %d\n", m.NativeControlPendingPeak, m.NativeStatePendingPeak)
	fmt.Fprintln(w, "# TYPE astra_send_native_state_queue_peak_seconds gauge")
	fmt.Fprintf(w, "astra_send_native_state_queue_peak_seconds %g\n", float64(m.NativeStateQueueMicrosPeak)/1_000_000)
}
