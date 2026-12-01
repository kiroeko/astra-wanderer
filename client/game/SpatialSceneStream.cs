using Astra.Network;
using Godot;

namespace Astra.Game;

/// <summary>Streams scene detail while a lightweight overview covers the whole map.</summary>
internal sealed class SpatialSceneStream : IDisposable
{
    private const int ConcurrentLoads = 4;
    private const int InstallsPerFrame = 2;
    private const int VisualPriority = 0, DetailPriority = 1, LinkPriority = 2, CollisionPriority = 3;

    private enum Level { Proxy, Detail }
    private readonly record struct Request(uint Chunk, Level Level);
    private readonly record struct Demand(Level Level, int Priority);
    private readonly record struct Loaded(Level Level, Node3D Node, double KeepUntil);
    private readonly record struct Link(string? FromArea, uint[] Chunks);

    private readonly Node3D _root;
    private readonly SpatialOctree _index;
    private readonly SpatialOctree? _areaIndex, _prefetchIndex;
    private readonly BackendTerrainPolicy _policy;
    private readonly BackendSpatialBody _body;
    private readonly BackendSceneChunk[] _chunks;
    private readonly BackendSceneArea[] _areas;
    private readonly Link[] _links;
    private readonly string _sceneRoot;
    private readonly string _overviewPath;
    private readonly Dictionary<string, uint> _chunkIds = new(StringComparer.Ordinal);
    private readonly Dictionary<uint, Demand> _wanted = [];
    private readonly Dictionary<uint, Loaded> _loaded = [];
    private readonly HashSet<Request> _pending = [];
    private readonly HashSet<Request> _failed = [];
    private readonly Dictionary<uint, Node3D> _overviewPieces = [];
    private Node3D? _overview;
    private bool _overviewPending, _stopping;

    internal SpatialSceneStream(Node3D root, BackendSpatialMap map, BackendSceneIndex directory)
    {
        _root = root;
        _policy = directory.Terrain;
        _body = map.Body;
        _chunks = directory.Chunks;
        _areas = directory.Areas;
        var areaIds = new HashSet<string>(StringComparer.Ordinal);
        var names = new HashSet<string>(StringComparer.Ordinal);
        if (!SafeName(map.Scenes) || !SafeName(_policy.OverviewScene) || _areas.Length > 1_024 ||
            directory.PrefetchLinks.Length > 4_096 || _policy.FogStart < 0 || _policy.FogEnd <= _policy.FogStart ||
            !ValidReach(_policy.Detail) || !ValidReach(_policy.Proxy) || _policy.LookaheadMs > 5_000 || _policy.RetainMs > 60_000)
            throw new InvalidDataException("Invalid terrain streaming policy.");
        names.Add(_policy.OverviewScene);
        foreach (var area in _areas)
            if (area is null || !SafeName(area.Id) || !areaIds.Add(area.Id))
                throw new InvalidDataException("Invalid spatial area.");
        for (uint id = 0; id < _chunks.Length; id++)
        {
            var chunk = _chunks[id];
            if (chunk is null || !SafeName(chunk.Id) || !names.Add(chunk.Id) ||
                chunk.ProxyScene is { } proxy && (!SafeName(proxy) || !names.Add(proxy)) ||
                chunk.Area is { } area && !areaIds.Contains(area))
                throw new InvalidDataException("Invalid spatial scene names or area.");
            _chunkIds.Add(chunk.Id, id);
        }
        _links = new Link[directory.PrefetchLinks.Length];
        for (var i = 0; i < _links.Length; i++)
        {
            var link = directory.PrefetchLinks[i];
            if (link?.Targets is null || link.Targets.Length is 0 or > 64 ||
                link.FromArea is { } from && !areaIds.Contains(from) ||
                link.Targets.Any(name => name is null || !_chunkIds.ContainsKey(name)))
                throw new InvalidDataException("Invalid scene prefetch link.");
            _links[i] = new(link.FromArea, link.Targets.Select(name => _chunkIds[name]).ToArray());
        }
        _index = new SpatialOctree(map.Bounds, _chunks.Select(chunk => chunk.Bounds).ToArray());
        try
        {
            if (_areas.Length != 0)
                _areaIndex = new SpatialOctree(map.Bounds, _areas.Select(area => area.Bounds).ToArray());
            if (_links.Length != 0)
                _prefetchIndex = new SpatialOctree(map.Bounds, directory.PrefetchLinks.Select(link => link.Trigger).ToArray());
        }
        catch (InvalidDataException)
        {
            Dispose();
            throw;
        }
        _sceneRoot = $"res://Worlds/{map.Scenes}/";
        _overviewPath = _sceneRoot + _policy.OverviewScene + ".tscn";
        _overviewPending = BeginLoad(_overviewPath);
    }

    internal string? Error { get; private set; }
    internal bool Finished => _pending.Count == 0 && !_overviewPending;
    internal BackendSceneArea? CurrentArea { get; private set; }

    internal void Update(Vector3 position, Vector3 velocity, double now)
    {
        _wanted.Clear();
        if (!_stopping)
        {
            var point = ToPoint(position);
            var location = new SceneBox(point, point);
            CurrentArea = FindArea(location);
            var area = CurrentArea?.Id;
            WantNearby(point, _policy.Proxy, area, Level.Proxy, VisualPriority);
            WantNearby(point, _policy.Detail, area, Level.Detail, DetailPriority);
            if (_prefetchIndex is not null)
            {
                foreach (var entry in _prefetchIndex.Query(location))
                {
                    var link = _links[entry];
                    if (link.FromArea != area)
                        continue;
                    foreach (var id in link.Chunks)
                        Want(id, Level.Detail, LinkPriority);
                }
            }

            var ahead = position + velocity * (_policy.LookaheadMs / 1000f);
            foreach (var id in _index.Query(CollisionVolume(position, ahead)))
                Want(id, Level.Detail, CollisionPriority);
        }

        CompleteOverview();
        CompleteLoads(now);
        foreach (var id in _loaded.Keys.ToArray())
        {
            var current = _loaded[id];
            if (_wanted.TryGetValue(id, out var demand))
            {
                if (current.Level == demand.Level)
                    _loaded[id] = current with { KeepUntil = now + _policy.RetainMs / 1000.0 };
            }
            else if (now >= current.KeepUntil)
            {
                Unload(id);
            }
        }
        if (_pending.Count >= ConcurrentLoads)
            return;
        foreach (var (id, demand) in _wanted.OrderByDescending(pair => pair.Value.Priority).ThenBy(pair => pair.Key))
        {
            if (_pending.Count >= ConcurrentLoads)
                break;
            // Leave a lane for required collision while low-detail assets stream.
            if (demand.Level == Level.Proxy && _pending.Count >= ConcurrentLoads - 1)
                break;
            var request = new Request(id, demand.Level);
            if (_pending.Contains(request) || _loaded.TryGetValue(id, out var current) &&
                (current.Level == demand.Level || (current.Level > demand.Level && now < current.KeepUntil)))
                continue;
            if (BeginLoad(PathFor(request)))
                _pending.Add(request);
            else
                _failed.Add(request);
        }
    }

    internal bool ReadyFor(Vector3 position, Vector3 next)
    {
        if (_stopping)
            return false;
        foreach (var id in _index.Query(CollisionVolume(position, next)))
            if (!_loaded.TryGetValue(id, out var scene) || scene.Level != Level.Detail)
                return false;
        return true;
    }

    private BackendSceneArea? FindArea(SceneBox location)
    {
        if (_areaIndex is not null)
            foreach (var id in _areaIndex.Query(location))
                if (_areas[id].Bounds.ContainsArea(location.Min))
                    return _areas[id];
        return null;
    }

    private void WantNearby(ScenePoint p, BackendSceneReach reach, string? area, Level level, int priority)
    {
        var bounds = new SceneBox(new(p.X - reach.Horizontal, p.Y - reach.Below, p.Z - reach.Horizontal),
            new(p.X + reach.Horizontal, p.Y + reach.Above, p.Z + reach.Horizontal));
        foreach (var id in _index.Query(bounds))
        {
            var chunk = _chunks[id];
            if (chunk.Area != area || (level == Level.Proxy && chunk.ProxyScene is null))
                continue;
            var dx = (long)Math.Clamp(p.X, chunk.Bounds.Min.X, chunk.Bounds.Max.X) - p.X;
            var dz = (long)Math.Clamp(p.Z, chunk.Bounds.Min.Z, chunk.Bounds.Max.Z) - p.Z;
            if (dx * dx + dz * dz <= (long)reach.Horizontal * reach.Horizontal)
                Want(id, level, priority);
        }
    }

    private void Want(uint id, Level level, int priority)
    {
        if (!_failed.Contains(new(id, level)) && (!_wanted.TryGetValue(id, out var prior) || priority > prior.Priority))
            _wanted[id] = new(level, priority);
    }

    private string PathFor(Request request) => _sceneRoot +
        (request.Level == Level.Detail ? _chunks[request.Chunk].Id : _chunks[request.Chunk].ProxyScene) + ".tscn";

    private bool BeginLoad(string path)
    {
        if (ResourceLoader.LoadThreadedRequest(path, "PackedScene", cacheMode: ResourceLoader.CacheMode.Ignore) == Godot.Error.Ok)
            return true;
        Error = $"无法加载场景 {path}。请检查客户端地图版本。";
        return false;
    }

    private void CompleteOverview()
    {
        if (!_overviewPending)
            return;
        var status = ResourceLoader.LoadThreadedGetStatus(_overviewPath);
        if (status == ResourceLoader.ThreadLoadStatus.InProgress)
            return;
        _overviewPending = false;
        if (status != ResourceLoader.ThreadLoadStatus.Loaded)
        {
            if (!_stopping)
                Error = $"无法读取远景 {_overviewPath}。";
            return;
        }
        var scene = ResourceLoader.LoadThreadedGet(_overviewPath) as PackedScene;
        if (_stopping || Instantiate(scene, _overviewPath, visualOnly: true) is not { } overview)
            return;
        foreach (var child in overview.GetChildren())
        {
            if (child is Node3D node && _chunkIds.TryGetValue(node.Name.ToString(), out var id))
            {
                _overviewPieces.Add(id, node);
                node.Visible = !_loaded.ContainsKey(id);
            }
        }
        _overview = overview;
        _root.AddChild(overview);
    }

    private void CompleteLoads(double now)
    {
        var installed = 0;
        foreach (var request in _pending.ToArray())
        {
            var id = request.Chunk;
            var path = PathFor(request);
            var status = ResourceLoader.LoadThreadedGetStatus(path);
            if (status == ResourceLoader.ThreadLoadStatus.InProgress)
                continue;
            var use = !_stopping && _wanted.TryGetValue(id, out var demand) && demand.Level == request.Level;
            if (status != ResourceLoader.ThreadLoadStatus.Loaded)
            {
                _pending.Remove(request);
                _failed.Add(request);
                if (use)
                    Error = $"无法读取地块 {path}。";
                continue;
            }
            if (use && installed >= InstallsPerFrame)
                continue;
            _pending.Remove(request);
            var scene = ResourceLoader.LoadThreadedGet(path) as PackedScene;
            if (!use)
                continue;
            var node = Instantiate(scene, path, visualOnly: request.Level == Level.Proxy);
            if (node is null)
            {
                _failed.Add(request);
                continue;
            }
            Unload(id);
            _root.AddChild(node);
            _loaded[id] = new(request.Level, node, now + _policy.RetainMs / 1000.0);
            if (_overviewPieces.TryGetValue(id, out var piece))
                piece.Hide();
            installed++;
        }
    }

    private Node3D? Instantiate(PackedScene? scene, string path, bool visualOnly)
    {
        var instance = scene?.Instantiate();
        if (instance is Node3D node && (!visualOnly || IsVisualOnly(node)))
            return node;
        instance?.Free();
        Error = $"地块场景 {path} 无效。远景资源应只包含视觉节点。";
        return null;
    }

    private static bool IsVisualOnly(Node node) => node is not CollisionObject3D && node.GetChildren().All(IsVisualOnly);

    internal void Stop()
    {
        _stopping = true;
        foreach (var id in _loaded.Keys.ToArray())
            Unload(id);
        _overview?.QueueFree();
        _overview = null;
        _overviewPieces.Clear();
    }

    private void Unload(uint id)
    {
        if (!_loaded.Remove(id, out var scene))
            return;
        _root.RemoveChild(scene.Node);
        scene.Node.QueueFree();
        if (_overviewPieces.TryGetValue(id, out var piece))
            piece.Show();
    }

    private SceneBox CollisionVolume(Vector3 from, Vector3 to)
    {
        var padding = (_body.Radius + 250) / 1000f;
        var min = (from.Min(to) - new Vector3(padding, 0.6f, padding)) * 1000;
        var max = (from.Max(to) + new Vector3(padding, (_body.Height + 200) / 1000f, padding)) * 1000;
        return new(new(Mathf.FloorToInt(min.X), Mathf.FloorToInt(min.Y), Mathf.FloorToInt(min.Z)),
            new(Mathf.CeilToInt(max.X), Mathf.CeilToInt(max.Y), Mathf.CeilToInt(max.Z)));
    }

    private static ScenePoint ToPoint(Vector3 point) =>
        new(Mathf.RoundToInt(point.X * 1000), Mathf.RoundToInt(point.Y * 1000), Mathf.RoundToInt(point.Z * 1000));

    private static bool ValidReach(BackendSceneReach reach) =>
        reach.Horizontal is > 0 and <= 4_000_000 && reach.Below is >= 0 and <= 4_000_000 && reach.Above is >= 0 and <= 4_000_000;

    private static bool SafeName(string name) => !string.IsNullOrEmpty(name) && name.Length <= 64 &&
        name.All(c => c is >= 'a' and <= 'z' or >= '0' and <= '9' or '-' or '_');

    public void Dispose()
    {
        _prefetchIndex?.Dispose();
        _areaIndex?.Dispose();
        _index.Dispose();
    }
}
