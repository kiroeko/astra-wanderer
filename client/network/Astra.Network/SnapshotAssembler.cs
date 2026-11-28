using Astra.Network.Wire;
using Google.Protobuf;

namespace Astra.Network;

internal sealed class SnapshotAssembler
{
    internal const int MaxDatagramBytes = 16 * 1024;
    private const int PartDataBytes = MaxDatagramBytes - 64;
    private static readonly uint SnapshotTag = WireFormat.MakeTag(Packet.SnapshotFieldNumber, WireFormat.WireType.LengthDelimited);

    private ulong _epoch;
    private ulong _tick;
    private int _totalBytes;
    private int _receivedParts;
    private byte[]? _buffer;

    internal void Reset(ulong epoch = 0, ulong baselineTick = 0)
    {
        _epoch = epoch;
        _tick = baselineTick;
        _totalBytes = _receivedParts = 0;
        _buffer = null;
    }

    internal void ObserveComplete(ulong tick)
    {
        if (tick >= _tick)
        {
            _tick = tick;
            _totalBytes = _receivedParts = 0;
        }
    }

    internal Snapshot? Apply(SnapshotPart part, bool unreliable, int packetBytes)
    {
        if (part.Epoch != _epoch || part.Tick < _tick || part.Tick == _tick && _totalBytes == 0)
            return null;
        if (!unreliable || packetBytes > MaxDatagramBytes || part.Tick >= (1UL << 52) ||
            part.TotalBytes is <= MaxDatagramBytes or > NativeTransport.MaxPacketBytes)
            throw new InvalidDataException("Invalid snapshot part envelope.");

        var totalBytes = (int)part.TotalBytes;
        var partCount = (totalBytes + PartDataBytes - 1) / PartDataBytes;
        if (part.Index >= partCount)
            throw new InvalidDataException("Invalid snapshot part index.");

        var offset = (int)part.Index * PartDataBytes;
        var sliceLength = Math.Min(PartDataBytes, totalBytes - offset);
        if (part.Data.Length != sliceLength)
            throw new InvalidDataException("Invalid snapshot part length.");

        if (part.Tick > _tick)
        {
            _tick = part.Tick;
            _totalBytes = totalBytes;
            _receivedParts = 0;
        }
        else if (_totalBytes != totalBytes)
            throw new InvalidDataException("Snapshot parts disagree on the total length.");

        var buffer = _buffer ??= new byte[NativeTransport.MaxPacketBytes];
        var bytes = buffer.AsSpan(offset, sliceLength);
        var bit = 1 << (int)part.Index;
        if ((_receivedParts & bit) != 0)
        {
            if (!part.Data.Span.SequenceEqual(bytes))
                throw new InvalidDataException("Conflicting duplicate snapshot part.");
            return null;
        }

        part.Data.Span.CopyTo(bytes);
        _receivedParts |= bit;
        if (_receivedParts != (1 << partCount) - 1)
            return null;

        // The buffer must contain exactly one Packet.Snapshot field.
        using var input = new CodedInputStream(buffer, 0, totalBytes);
        if (input.ReadTag() != SnapshotTag)
            throw new InvalidDataException("Snapshot parts do not contain a snapshot.");
        var snapshot = new Snapshot();
        input.ReadMessage(snapshot);
        if (input.ReadTag() != 0 || snapshot.Epoch != _epoch || snapshot.Tick != _tick)
            throw new InvalidDataException("Snapshot does not match the part envelope.");

        ObserveComplete(snapshot.Tick);
        return snapshot;
    }
}
