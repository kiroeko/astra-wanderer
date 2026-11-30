using Astra.Network;
using Godot;

namespace Astra.Game;

/// <summary>Streams packaged Godot scenes from the map's immutable spatial index.</summary>
internal sealed class SpatialSceneStream : IDisposable
{
    private const int ConcurrentLoads = 4;
    private const int SceneInstallsPerFrame = 2;
    private const double RetainSeconds = 1.5;
    private readonly Node3D _root;
    private readonly SpatialOctree _index;
    private readonly string[] _paths;
    private readonly Dictionary<uint, bool> _wanted = [];
    private readonly Dictionary<uint, Node3D> _loaded = [];
    private readonly Dictionary<uint, double> _retainedUntil = [];
    private readonly HashSet<uint> _pending = [];
    private bool _stopping;

    internal SpatialSceneStream(Node3D root, BackendSpatialMap map, BackendSceneIndex directory)
    {
        _root = root;
        if (!SafeName(map.Scenes) || directory.Chunks.Any(chunk => chunk is null || !SafeName(chunk.Id)) ||
            directory.Chunks.Select(chunk => chunk.Id).Distinct(StringComparer.Ordinal).Count() != directory.Chunks.Length)
            throw new InvalidDataException("Invalid spatial scene names.");

        _paths = directory.Chunks.Select(chunk => $"res://Worlds/{map.Scenes}/{chunk.Id}.tscn").ToArray();
        _index = new SpatialOctree(map.Bounds, directory.Chunks);
    }

    internal string? Error { get; private set; }
    internal bool Finished => _pending.Count == 0;

    internal void Update(Vector3 position, Vector3 ahead, double now)
    {
        _wanted.Clear();
        if (!_stopping && Error is null)
        {
            // Render the ground below a flyer and load likely collision
            // dependencies along the route with higher priority.
            foreach (var id in _index.Query(Volume(position, position, new(18, 28, 18))))
                _wanted[id] = false;
            foreach (var id in _index.Query(Volume(position, ahead, new(4, 3, 4))))
                _wanted[id] = true;
        }

        CompleteLoads();
        foreach (var id in _loaded.Keys.ToArray())
        {
            if (_wanted.ContainsKey(id))
                _retainedUntil[id] = now + RetainSeconds;
            else if (!_retainedUntil.TryGetValue(id, out var until) || now >= until)
                Unload(id);
        }

        if (_stopping || Error is not null)
            return;
        foreach (var pair in _wanted.OrderByDescending(pair => pair.Value).ThenBy(pair => pair.Key))
        {
            if (_pending.Count == ConcurrentLoads)
                break;
            var id = pair.Key;
            if (_loaded.ContainsKey(id) || _pending.Contains(id))
                continue;
            var path = _paths[id];
            if (ResourceLoader.LoadThreadedRequest(path, "PackedScene", cacheMode: ResourceLoader.CacheMode.Ignore) != Godot.Error.Ok)
            {
                Error = $"无法加载地块 {_paths[id]}。请检查客户端地图版本。";
                break;
            }
            _pending.Add(id);
        }
    }

    internal bool ReadyFor(Vector3 position, Vector3 next)
    {
        if (_stopping || Error is not null)
            return false;
        foreach (var id in _index.Query(Volume(position, next, new(0.9f, 2.3f, 0.9f))))
            if (!_loaded.ContainsKey(id))
                return false;
        return true;
    }

    private void CompleteLoads()
    {
        var installed = 0;
        foreach (var id in _pending.ToArray())
        {
            var status = ResourceLoader.LoadThreadedGetStatus(_paths[id]);
            if (status == ResourceLoader.ThreadLoadStatus.InProgress)
                continue;
            if (status != ResourceLoader.ThreadLoadStatus.Loaded)
            {
                _pending.Remove(id);
                if (!_stopping && _wanted.ContainsKey(id))
                    Error = $"地块 {_paths[id]} 读取失败。";
                continue;
            }
            var use = !_stopping && _wanted.ContainsKey(id);
            if (use && installed == SceneInstallsPerFrame)
                continue;
            _pending.Remove(id);
            var scene = ResourceLoader.LoadThreadedGet(_paths[id]) as PackedScene;
            if (!use)
                continue;
            var instance = scene?.Instantiate();
            if (instance is not Node3D node)
            {
                instance?.Free();
                Error = $"地块 {_paths[id]} 缺少 3D 场景。";
                continue;
            }
            _root.AddChild(node);
            _loaded.Add(id, node);
            installed++;
        }
    }

    internal void Stop()
    {
        _stopping = true;
        foreach (var id in _loaded.Keys.ToArray())
            Unload(id);
    }

    private void Unload(uint id)
    {
        var node = _loaded[id];
        _root.RemoveChild(node);
        node.QueueFree();
        _loaded.Remove(id);
        _retainedUntil.Remove(id);
    }

    private static bool SafeName(string name) => !string.IsNullOrEmpty(name) && name.Length <= 64 &&
        name.All(c => c is >= 'a' and <= 'z' or >= '0' and <= '9' or '-' or '_');

    private static SceneBox Volume(Vector3 from, Vector3 to, Vector3 margin)
    {
        var min = (from.Min(to) - margin) * 1000;
        var max = (from.Max(to) + margin) * 1000;
        return new(new(Mathf.FloorToInt(min.X), Mathf.FloorToInt(min.Y), Mathf.FloorToInt(min.Z)),
            new(Mathf.CeilToInt(max.X), Mathf.CeilToInt(max.Y), Mathf.CeilToInt(max.Z)));
    }

    public void Dispose() => _index.Dispose();
}
