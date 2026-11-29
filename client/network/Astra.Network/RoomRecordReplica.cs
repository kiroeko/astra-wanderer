using System.Collections.ObjectModel;
using Astra.Network.Wire;
using Google.Protobuf;

namespace Astra.Network;

/// <summary>Assemble ordered reliable parts, publishing one complete view change per source tick.</summary>
internal sealed class RoomRecordReplica
{
    private const int MaxRecords = 65_536, MaxViewBytes = 32 << 20;
    private const int MaxPartEntries = 128, MaxPartBytes = 24 << 10;
    private const int MaxProjectionEntries = 128, MaxProjectionPacketBytes = 16 << 10;
    private readonly Dictionary<RoomRecordKey, ReadOnlyMemory<byte>> _records = [];
    private readonly Dictionary<RoomRecordKey, ProjectedRoomRecord> _projected = [];
    private readonly Dictionary<string, HashSet<string>> _unreliableFields = new(StringComparer.Ordinal);
    private readonly Dictionary<RoomRecordKey, ReadOnlyMemory<byte>> _upserts = [];
    private readonly HashSet<RoomRecordKey> _removed = [];
    private int _viewBytes, _projectionBytes, _upsertBytes, _replacedBytes, _newKeys;
    private ulong _pendingTick, _pendingInput;
    private uint _nextPart;

    internal RoomRecordReplica() => Records = new ReadOnlyDictionary<RoomRecordKey, ReadOnlyMemory<byte>>(_records);
    internal IReadOnlyDictionary<RoomRecordKey, ReadOnlyMemory<byte>> Records { get; }
    internal bool Ready { get; private set; }
    internal ulong Tick { get; private set; }
    internal ulong InputAcknowledged { get; private set; }
    internal event Action<bool, IReadOnlyDictionary<RoomRecordKey, ReadOnlyMemory<byte>>, IReadOnlyCollection<RoomRecordKey>>? Committed;
    internal event System.Action? Resetting;

    internal void Reset()
    {
        Ready = false;
        Tick = InputAcknowledged = _pendingTick = _pendingInput = 0;
        _viewBytes = _projectionBytes = 0;
        _records.Clear();
        _projected.Clear();
        _unreliableFields.Clear();
        ClearParts();
        Resetting?.Invoke();
    }

    internal void BeginBaseline(Welcome welcome)
    {
        Reset();
        if (welcome.StateContracts is { } contracts)
            ConfigureProjection(contracts);
        _pendingTick = welcome.Baseline.Tick;
        _pendingInput = welcome.Baseline.LastInputSequence;
        if (welcome.RecordBaselinePending)
        {
            if (welcome.Records.Count != 0)
                throw new InvalidDataException("Deferred record baseline contained inline values.");
            return;
        }
        if (welcome.Records.Count > MaxPartEntries)
            throw new InvalidDataException("Oversized inline record baseline.");
        foreach (var record in welcome.Records)
            StageValue(record);
        if (_upsertBytes > MaxPartBytes)
            throw new InvalidDataException("Oversized inline record baseline.");
        Commit();
    }

    internal AuthorityUpdate? Apply(RecordPatch patch)
    {
        if (Ready && patch.Tick <= Tick)
            return null;
        var count = patch.Upserts.Count + patch.Removed.Count;
        var size = patch.CalculateSize();
        if (count == 0 || count > MaxPartEntries || size + 1 + CodedOutputStream.ComputeLengthSize(size) > MaxPartBytes ||
            patch.Tick >= (1UL << 52) || patch.PartIndex != _nextPart || patch.LastInputSequence < InputAcknowledged)
            throw new InvalidDataException("Invalid record part bounds or sequence.");
        if (_nextPart == 0 && Ready)
        {
            _pendingTick = patch.Tick;
            _pendingInput = patch.LastInputSequence;
        }
        if (patch.Tick != _pendingTick || patch.LastInputSequence != _pendingInput)
            throw new InvalidDataException("Changed tick or input watermark within a record update.");
        foreach (var entry in patch.Removed)
        {
            var key = Key(entry);
            if (!_records.TryGetValue(key, out var prior) || _upserts.ContainsKey(key) || !_removed.Add(key))
                throw new InvalidDataException("Invalid room record removal.");
            _replacedBytes += Charge(key, prior);
        }
        foreach (var entry in patch.Upserts)
            StageValue(entry);
        _nextPart++;
        if (patch.MoreParts)
            return null;
        var baseline = !Ready;
        Commit();
        return new(Tick, AuthorityStream.Records, baseline) { ConsumedInputSequence = InputAcknowledged };
    }

    internal bool TryGetProjection(RoomRecordKey key, out ProjectedRoomRecord record) => _projected.TryGetValue(key, out record);

    internal bool ApplyProjection(RecordProjection projection)
    {
        var size = projection.CalculateSize();
        if (projection.Tick is 0 or >= (1UL << 52) || projection.Items.Count is 0 or > MaxProjectionEntries ||
            size + 1 + CodedOutputStream.ComputeLengthSize(size) > MaxProjectionPacketBytes)
            throw new InvalidDataException("Invalid record projection bounds.");

        var keys = new HashSet<RoomRecordKey>(projection.Items.Count);
        foreach (var entry in projection.Items)
        {
            if (!keys.Add(Key(entry.Key)) || entry.Data.Length is 0 or > 1024 ||
                entry.AnchorTick == 0 || entry.AnchorTick > projection.Tick)
                throw new InvalidDataException("Invalid record projection field.");
        }

        var updated = false;
        foreach (var entry in projection.Items)
        {
            var key = new RoomRecordKey(entry.Key.Collection, entry.Key.Id);
            if (!_projected.TryGetValue(key, out var previous) || previous.AnchorTick != entry.AnchorTick || previous.Tick >= projection.Tick)
                continue;
            var bytes = _projectionBytes - ProjectionCharge(previous) + entry.Data.Length;
            if (bytes > MaxViewBytes)
                continue;
            _projected[key] = new(entry.AnchorTick, projection.Tick, entry.Data.Memory);
            _projectionBytes = bytes;
            updated = true;
        }
        return updated;
    }

    private void ConfigureProjection(StateContracts contracts)
    {
        foreach (var contract in contracts.Collections)
        {
            if (contract.UnreliableFields.Count == 0)
                continue;
            var fields = new HashSet<string>(StringComparer.Ordinal);
            foreach (var field in contract.UnreliableFields)
                if (!StateSchema.ValidName(field, 32) || field.Contains('.') || !fields.Add(field) ||
                    !contract.Fields.TryGetValue(field, out var type) || !StateSchema.ValidType(type))
                    throw new InvalidDataException("Invalid room projection field declaration.");
            if (!StateSchema.ValidName(contract.Collection, 32) || !_unreliableFields.TryAdd(contract.Collection, fields))
                throw new InvalidDataException("Invalid room projection collection.");
        }
    }

    private void StageValue(StateRecord entry)
    {
        var key = Key(entry.Key);
        if (entry.Data.Length > 1024 || _upserts.Count == MaxRecords ||
            _removed.Contains(key) || !_upserts.TryAdd(key, entry.Data.Memory))
            throw new InvalidDataException("Invalid room record value.");
        _upsertBytes += Charge(key, entry.Data.Memory);
        if (_upsertBytes > MaxViewBytes)
            throw new InvalidDataException("Room record values exceed capacity.");
        if (_records.TryGetValue(key, out var prior))
            _replacedBytes += Charge(key, prior);
        else
            _newKeys++;
    }

    private void Commit()
    {
        int size = _viewBytes - _replacedBytes + _upsertBytes;
        if (_records.Count - _removed.Count + _newKeys > MaxRecords || size > MaxViewBytes)
            throw new InvalidDataException("Room record view exceeds capacity.");
        var baseline = !Ready;
        foreach (var key in _removed)
        {
            _records.Remove(key);
            if (_projected.Remove(key, out var projected))
                _projectionBytes -= ProjectionCharge(projected);
        }
        foreach (var (key, value) in _upserts)
        {
            _records[key] = value;
            if (_unreliableFields.TryGetValue(key.Collection, out var fields))
            {
                var separator = key.Id.LastIndexOf('.');
                if (separator > 0 && fields.Contains(key.Id[(separator + 1)..]))
                {
                    if (_projected.TryGetValue(key, out var previous))
                        _projectionBytes -= ProjectionCharge(previous);
                    _projected[key] = new(_pendingTick, _pendingTick, value);
                }
            }
        }
        _viewBytes = size;
        Ready = true;
        Tick = _pendingTick;
        InputAcknowledged = _pendingInput;
        try
        {
            Committed?.Invoke(baseline, _upserts, _removed);
        }
        finally
        {
            ClearParts();
        }
    }

    private void ClearParts()
    {
        _upserts.Clear();
        _removed.Clear();
        _nextPart = 0;
        _upsertBytes = _replacedBytes = _newKeys = 0;
    }

    private static int Charge(RoomRecordKey key, ReadOnlyMemory<byte> data) => key.Collection.Length + key.Id.Length + data.Length + 16;
    // A seed shares the value already retained by the reliable view.
    private static int ProjectionCharge(ProjectedRoomRecord record) => record.Tick == record.AnchorTick ? 0 : record.Data.Length;

    private static RoomRecordKey Key(RecordKey? key)
    {
        if (key is null || !StateSchema.ValidName(key.Collection, 32) || !StateSchema.ValidName(key.Id, 48))
            throw new InvalidDataException("Invalid room record key.");
        return new(key.Collection, key.Id);
    }
}
