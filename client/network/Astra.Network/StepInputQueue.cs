using System.Runtime.InteropServices;
using Astra.Network.Wire;
using Google.Protobuf;

namespace Astra.Network;

public readonly record struct StepInputSample(ulong Sequence, ulong ClientTick, ReadOnlyMemory<byte> Payload);

internal sealed class StepInputQueue
{
    private const int MaxBatch = 8;
    private const int MaxPayload = 256;
    private readonly List<StepInputSample> _pending = [];
    private int _sent;
    private ulong _last;

    internal int Capacity { get; private set; }
    internal ulong Acknowledged { get; private set; }
    internal ReadOnlySpan<StepInputSample> Pending => CollectionsMarshal.AsSpan(_pending);

    internal bool TryQueue(ulong clientTick, ReadOnlySpan<byte> payload, out ulong sequence)
    {
        sequence = 0;
        if (_pending.Count >= Capacity || clientTick >= (1UL << 52) || payload.Length > MaxPayload || _last == ulong.MaxValue)
            return false;
        sequence = ++_last;
        _pending.Add(new(sequence, clientTick, payload.ToArray()));
        return true;
    }

    internal void Resume(int capacity, ulong consumed)
    {
        // A process restoring only its seat token starts at the current server watermark.
        _last = Math.Max(_last, consumed);
        Confirm(consumed);
        if (_pending.Count > capacity)
            throw new InvalidDataException("Server input window is smaller than pending input.");
        Capacity = capacity;
        _sent = 0;
    }

    internal void Confirm(ulong consumed)
    {
        if (consumed < Acknowledged || consumed > _last)
            throw new InvalidDataException("Invalid fixed-step input acknowledgement.");
        var count = (int)Math.Min((ulong)_pending.Count, consumed - Acknowledged);
        if (count > 0)
        {
            _pending.RemoveRange(0, count);
            _sent = Math.Max(0, _sent - count);
        }
        Acknowledged = consumed;
    }

    internal void Flush(NativeTransport transport, ulong epoch)
    {
        if (_sent == _pending.Count)
            return;
        var batch = new InputBatch { Epoch = epoch, FirstSequence = _pending[_sent].Sequence };
        var end = Math.Min(_pending.Count, _sent + MaxBatch);
        for (var i = _sent; i < end; i++)
        {
            var sample = _pending[i];
            batch.Samples.Add(new InputSample { ClientTick = sample.ClientTick, Payload = ByteString.CopyFrom(sample.Payload.Span) });
        }
        if (transport.Send(new Packet { Inputs = batch }.ToByteArray(), reliable: true))
            _sent = end;
    }

    internal void Reset()
    {
        Capacity = _sent = 0;
        Acknowledged = _last = 0;
        _pending.Clear();
    }
}
