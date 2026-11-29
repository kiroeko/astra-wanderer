using System.Text.Json;
using System.Text;

namespace Astra.Network;

/// <summary>Ground collision from the current map release, driven by the room's serial update loop.</summary>
public sealed class MapCollisionStream : IDisposable
{
    private const int PrefetchRadius = 1;
    private const int RetainRadius = 2;
    private const double RetrySeconds = 0.75;
    private readonly Func<BackendMapCell, CancellationToken, Task<BackendMapBlocker[]>> _read;
    private readonly NativeTransport.NativeMapRect _bounds;
    private readonly Dictionary<BackendMapCell, BackendMapBlocker[]> _resident = [];
    private readonly Dictionary<BackendMapCell, Request> _pending = [];
    private readonly Dictionary<BackendMapCell, double> _retryAt = [];
    private readonly List<BackendMapCell> _wanted = [];
    private HashSet<string> _openDoors = new(StringComparer.Ordinal);
    private BackendMapCell? _center;
    private CellRange? _lastQuery;
    private BackendMapBlocker[] _candidateBlockers = [];
    private NativeTransport.NativeMapRect[] _nativeCandidates = [];
    private bool _disposed;

    internal MapCollisionStream(BackendMap map, Func<BackendMapCell, CancellationToken, Task<BackendMapBlocker[]>> read)
    {
        if (map.CellSize <= 0 || !Valid(map.Bounds) || !Contains(map.Bounds, map.Camp) ||
            string.IsNullOrEmpty(map.Key) || map.Revision is not { Length: 64 } ||
            map.Revision.Any(c => c is not (>= '0' and <= '9') and not (>= 'a' and <= 'f')))
            throw new InvalidDataException("The room must supply a valid map descriptor.");
        Map = map;
        _read = read;
        _bounds = new(map.Bounds);
    }

    public BackendMap Map { get; }
    public IReadOnlyList<BackendMapBlocker> VisibleBlockers { get; private set; } = Array.Empty<BackendMapBlocker>();
    public event Action<IReadOnlyList<BackendMapBlocker>>? VisibleBlockersChanged;

    internal void Update(Position position, double now)
    {
        var center = CellAt(Clamp(position));
        var changed = _center != center;
        if (changed)
            SetCenter(center);

        foreach (var cell in _wanted)
        {
            if (_resident.ContainsKey(cell))
                continue;
            if (_pending.TryGetValue(cell, out var request))
            {
                if (!request.Result.IsCompleted)
                    continue;
                _pending.Remove(cell);
                request.Stop.Dispose();
                var blockers = request.Result.GetAwaiter().GetResult();
                if (blockers is null)
                    _retryAt[cell] = now + RetrySeconds;
                else
                {
                    _resident.Add(cell, blockers);
                    changed = true;
                }
            }
            else if (!_retryAt.TryGetValue(cell, out var retry) || now >= retry)
            {
                _retryAt.Remove(cell);
                var stop = new CancellationTokenSource();
                _pending.Add(cell, new Request(stop, ReadAsync(cell, stop.Token)));
            }
        }
        if (changed)
            RefreshBlockers();
    }

    internal void ApplyDoorRecords(IReadOnlyDictionary<RoomRecordKey, ReadOnlyMemory<byte>>? records)
    {
        if (!Map.PuzzleDoors)
            return;
        var open = new HashSet<string>(StringComparer.Ordinal);
        if (records is not null)
            foreach (var (key, data) in records)
            {
                if (key.Collection != "puzzle.open-doors")
                    continue;
                var mechanism = Encoding.ASCII.GetString(data.Span);
                if (!ValidMechanism(mechanism))
                    throw new InvalidDataException("Invalid puzzle door state.");
                open.Add(mechanism);
            }
        if (_openDoors.SetEquals(open))
            return;
        _openDoors = open;
        RefreshBlockers();
    }

    internal static bool ValidMechanism(string key) => key.Length is > 0 and <= 64 &&
        key.All(c => c is >= 'a' and <= 'z' or >= '0' and <= '9' or '-' or '_');

    private void RefreshBlockers()
    {
        _lastQuery = null;
        var visible = Collect(_wanted.Where(_resident.ContainsKey));
        if (!VisibleBlockers.SequenceEqual(visible))
        {
            VisibleBlockers = visible;
            VisibleBlockersChanged?.Invoke(visible);
        }
    }

    /// <summary>Read authored-order candidates if all cells in the segment envelope are ready.</summary>
    public bool TryReadSegment(Position start, Position end, out IReadOnlyList<BackendMapBlocker> blockers)
    {
        var ready = PrepareSegment(start, end);
        blockers = ready ? _candidateBlockers : Array.Empty<BackendMapBlocker>();
        return ready;
    }

    internal Position Move(ActorState actor, MoveDirection direction)
    {
        var start = actor.Position;
        var speed = (long)Math.Max(0, actor.MoveUnitsPerTick);
        var end = new Position((int)Math.Clamp(start.X + Math.Sign(direction.X) * speed, Map.Bounds.Min.X, Map.Bounds.Max.X),
            (int)Math.Clamp(start.Z + Math.Sign(direction.Z) * speed, Map.Bounds.Min.Z, Map.Bounds.Max.Z));
        // Keep sending input when collision is pending. Authority can advance
        // the character while local prediction holds at the last safe sample.
        return direction == default || !PrepareSegment(start, end) ? start :
            NativeTransport.StepMapMove(actor, direction, in _bounds, _nativeCandidates);
    }

    private bool PrepareSegment(Position start, Position end)
    {
        if (!Contains(Map.Bounds, start) || !Contains(Map.Bounds, end))
            return false;
        var first = CellAt(new(Math.Min(start.X, end.X), Math.Min(start.Z, end.Z)));
        var last = CellAt(new(Math.Max(start.X, end.X), Math.Max(start.Z, end.Z)));
        var query = new CellRange(first, last);
        if (_lastQuery == query)
            return true;
        var width = (long)last.X - first.X + 1;
        var height = (long)last.Z - first.Z + 1;
        if (width * height > _resident.Count)
            return false;
        for (var x = first.X; x <= last.X; x++)
            for (var z = first.Z; z <= last.Z; z++)
                if (!_resident.ContainsKey(new(x, z)))
                    return false;
        _candidateBlockers = Collect(Cells(query));
        _nativeCandidates = _candidateBlockers.Select(blocker => new NativeTransport.NativeMapRect(blocker.Bounds)).ToArray();
        _lastQuery = query;
        return true;
    }

    private void SetCenter(BackendMapCell center)
    {
        _center = center;
        var first = CellAt(Map.Bounds.Min);
        var last = CellAt(Map.Bounds.Max);
        var near = new CellRange(new(Math.Max(first.X, center.X - PrefetchRadius), Math.Max(first.Z, center.Z - PrefetchRadius)),
            new(Math.Min(last.X, center.X + PrefetchRadius), Math.Min(last.Z, center.Z + PrefetchRadius)));
        _wanted.Clear();
        _wanted.Add(center);
        foreach (var cell in Cells(near))
            if (cell != center)
                _wanted.Add(cell);

        foreach (var cell in _resident.Keys.ToArray())
            if (Math.Abs(cell.X - center.X) > RetainRadius || Math.Abs(cell.Z - center.Z) > RetainRadius)
                _resident.Remove(cell);
        foreach (var (cell, request) in _pending.ToArray())
        {
            if (_wanted.Contains(cell))
                continue;
            _pending.Remove(cell);
            request.Cancel();
        }
        foreach (var cell in _retryAt.Keys.ToArray())
            if (!_wanted.Contains(cell))
                _retryAt.Remove(cell);
    }

    private async Task<BackendMapBlocker[]?> ReadAsync(BackendMapCell cell, CancellationToken stop)
    {
        try { return await _read(cell, stop).ConfigureAwait(false); }
        catch (Exception error) when (error is BackendException or IOException or HttpRequestException or
            JsonException or OperationCanceledException or ObjectDisposedException) { return null; }
    }

    private BackendMapBlocker[] Collect(IEnumerable<BackendMapCell> cells)
    {
        var unique = new Dictionary<uint, BackendMapBlocker>();
        foreach (var cell in cells)
            foreach (var blocker in _resident[cell])
                if (blocker.Mechanism is null || !_openDoors.Contains(blocker.Mechanism))
                    unique.TryAdd(blocker.Id, blocker);
        return unique.Values.OrderBy(blocker => blocker.Id).ToArray();
    }

    private static IEnumerable<BackendMapCell> Cells(CellRange range)
    {
        for (var x = range.First.X; x <= range.Last.X; x++)
            for (var z = range.First.Z; z <= range.Last.Z; z++)
                yield return new(x, z);
    }

    private Position Clamp(Position position) => new(Math.Clamp(position.X, Map.Bounds.Min.X, Map.Bounds.Max.X),
        Math.Clamp(position.Z, Map.Bounds.Min.Z, Map.Bounds.Max.Z));

    private BackendMapCell CellAt(Position position) => CellAt(Map, position);

    private static BackendMapCell CellAt(BackendMap map, Position position) =>
        new(Cell(position.X, map.CellSize), Cell(position.Z, map.CellSize));

    private static int Cell(int coordinate, int size) => coordinate / size - (coordinate % size < 0 ? 1 : 0);

    internal static bool BlockerInCell(BackendMap map, BackendMapCell cell, BackendMapRect blocker)
    {
        if (!Valid(blocker) || !Contains(map.Bounds, blocker.Min) || !Contains(map.Bounds, blocker.Max))
            return false;
        var min = CellAt(map, blocker.Min);
        var max = CellAt(map, blocker.Max);
        return min.X <= cell.X && max.X >= cell.X && min.Z <= cell.Z && max.Z >= cell.Z;
    }

    private static bool Contains(BackendMapRect bounds, Position p) =>
        bounds.Min.X <= p.X && p.X <= bounds.Max.X && bounds.Min.Z <= p.Z && p.Z <= bounds.Max.Z;

    private static bool Valid(BackendMapRect? rect) => rect is not null && rect.Min.X < rect.Max.X && rect.Min.Z < rect.Max.Z &&
        rect.Min.X >= -1_000_000 && rect.Min.Z >= -1_000_000 && rect.Max.X <= 1_000_000 && rect.Max.Z <= 1_000_000;

    public void Dispose()
    {
        if (_disposed)
            return;
        _disposed = true;
        foreach (var request in _pending.Values)
            request.Cancel();
        _pending.Clear();
        _resident.Clear();
        _candidateBlockers = [];
        _nativeCandidates = [];
        _lastQuery = null;
        VisibleBlockers = Array.Empty<BackendMapBlocker>();
        VisibleBlockersChanged = null;
    }

    private readonly record struct CellRange(BackendMapCell First, BackendMapCell Last);

    private sealed record Request(CancellationTokenSource Stop, Task<BackendMapBlocker[]?> Result)
    {
        internal void Cancel()
        {
            Stop.Cancel();
            Stop.Dispose();
        }
    }
}
