using System.Buffers.Binary;
using Astra.Network;
using Astra.Network.Wire;
using Godot;

namespace Astra.Game;

public partial class SpatialExpeditionView : Node3D
{
    private static readonly Vector3 CameraOffset = new(6, 5.5f, 9);
    private readonly Dictionary<uint, MeshInstance3D> _others = [];
    private readonly HashSet<uint> _visible = [];
    private readonly CancellationTokenSource _stop = new();
    private BackendSpatialMap _map = null!;
    private Task<BackendSceneIndex>? _directory;
    private SpatialSceneStream? _terrain;
    private CharacterBody3D _pawn = null!;
    private Camera3D _camera = null!;
    private Node3D _scenes = null!;
    private Godot.Environment _environment = null!;
    private bool _spawned, _enabled, _flying, _previousFlightKey, _closing;
    private Vector2 _axes;
    private Vector3 _velocity;
    private byte _facing;
    private double _time;
    private float _speed = 4.8f;
    private ulong _vaultAction;
    private string? _lastError;
    private string? _cameraArea;

    internal bool EntrySceneReady => _spawned && _terrain?.ReadyFor(_pawn.Position, _pawn.Position) == true;

    internal void Setup(BackendSpatialMap map, Func<CancellationToken, Task<BackendSceneIndex>> fetch)
    {
        _map = map;
        _directory = fetch(_stop.Token);
    }

    public override void _Ready()
    {
        _scenes = new Node3D { Name = "SceneChunks" };
        AddChild(_scenes);
        _environment = new Godot.Environment
        {
            BackgroundMode = Godot.Environment.BGMode.Color, BackgroundColor = new Color("#8ab6cc"),
            AmbientLightSource = Godot.Environment.AmbientSource.Color, AmbientLightColor = new Color("#dce9ee"),
            AmbientLightEnergy = 0.55f,
        };
        AddChild(new WorldEnvironment { Environment = _environment });
        AddChild(new DirectionalLight3D { RotationDegrees = new Vector3(-56, -34, 0), LightEnergy = 1.35f, ShadowEnabled = true });
        var radius = _map.Body.Radius / 1000f;
        var height = _map.Body.Height / 1000f;
        _pawn = new CharacterBody3D { Name = "Explorer", Position = ToVector(_map.Camp), FloorSnapLength = 0.32f };
        _pawn.AddChild(new CollisionShape3D { Position = new Vector3(0, height / 2, 0),
            Shape = new CapsuleShape3D { Radius = radius, Height = height } });
        _pawn.AddChild(ActorMesh(new Color("#f4bb72"), capsule: true));
        AddChild(_pawn);
        _camera = new Camera3D { Current = true, Fov = 58 };
        AddChild(_camera);
        SnapCamera();
    }

    internal PoseCorrection? UpdateRoom(GameClient client, bool input, Vector2 axes, double delta, Action<string> notice)
    {
        _time += delta;
        AcceptDirectory();
        if (client.State != ClientState.Active)
        {
            _spawned = false;
            _enabled = false;
        }
        else if (!_spawned && client.TryAuthoritativeActor(client.ActorId, out var saved))
        {
            _pawn.Position = new Vector3(saved.Position.X, saved.Position.Y, saved.Position.Z) / 1000;
            if (saved.MoveUnitsPerTick > 0)
                _speed = saved.MoveUnitsPerTick * client.TickRate / 1000f;
            _spawned = true;
            _velocity = Vector3.Zero;
            SnapCamera();
            notice("空格升高 · C 降低 · F 切换飞行 · E 互动");
        }
        _axes = input ? axes : Vector2.Zero;
        _enabled = input && _spawned;
        _terrain?.Update(_pawn.Position, _velocity, _time);
        if ((_terrain?.Error ?? _lastError) is { } error && error != _lastNotice)
        {
            _lastNotice = error;
            notice(error);
        }
        if (EntrySceneReady)
            client.UpdatePose(ToPosition(_pawn.Position));
        else
            client.Update();

        var corrected = client.TryTakePoseCorrection(out var correction);
        if (corrected)
        {
            var accepted = correction.Accepted;
            _pawn.Position = new Vector3(accepted.X, accepted.Y, accepted.Z) / 1000;
            _velocity = Vector3.Zero;
            notice("无法进入该区域。");
        }
        if (client.State == ClientState.Active)
        {
            if (client.TryAuthoritativeActor(client.ActorId, out var current) && current.MoveUnitsPerTick > 0)
                _speed = current.MoveUnitsPerTick * client.TickRate / 1000f;
            UpdateOthers(client);
            foreach (var receipt in client.Results)
            {
                if (receipt.Sequence != _vaultAction)
                    continue;
                _vaultAction = 0;
                notice(receipt.Code != ResultCode.Applied || receipt.Payload.IsEmpty ? "这里暂时无法互动。" :
                    receipt.Payload.Span[0] == 1 ? "已取得云桥钥匙。" : "宝箱已开启。");
            }
            foreach (var hit in client.Events)
                if (hit.Source == client.ActorId)
                    notice(hit.Kind == 2 ? $"命中 · {hit.Value}" : "挥空");
        }
        UpdateCamera(delta);
        return corrected ? correction : null;
    }

    private string? _lastNotice;

    public override void _PhysicsProcess(double delta)
    {
        if (!_enabled || _terrain is null || _closing)
            return;
        var flightKey = Input.IsActionPressed("spatial_flight");
        if (flightKey && !_previousFlightKey)
        {
            _flying = !_flying;
            _velocity.Y = 0;
        }
        _previousFlightKey = flightKey;
        var rise = Input.IsActionPressed("spatial_rise");
        if (rise)
            _flying = true;
        var vertical = _flying
            ? (rise ? 1 : 0) - (Input.IsActionPressed("spatial_lower") ? 1 : 0)
            : 0;
        var heading = new Vector3(_axes.X, 0, _axes.Y);
        if (heading.LengthSquared() > 0.01f)
        {
            _facing = Mathf.Abs(heading.X) > Mathf.Abs(heading.Z) ? (heading.X > 0 ? (byte)1 : (byte)3) :
                (heading.Z > 0 ? (byte)0 : (byte)2);
        }
        if (_flying)
        {
            heading.Y = vertical;
            _velocity = heading.LimitLength() * (_speed * 1.8f);
        }
        else
        {
            _velocity.X = heading.X * _speed;
            _velocity.Z = heading.Z * _speed;
            _velocity.Y = _pawn.IsOnFloor() ? -0.25f : Mathf.Max(-14, _velocity.Y - (float)delta * 24);
        }
        var body = _map.Body;
        var min = ToVector(_map.Bounds.Min) + new Vector3(body.Radius, 0, body.Radius) / 1000;
        var max = ToVector(_map.Bounds.Max) - new Vector3(body.Radius, body.Height, body.Radius) / 1000;
        var next = (_pawn.Position + _velocity * (float)delta).Clamp(min, max);
        if (!_terrain.ReadyFor(_pawn.Position, next))
            return;
        _pawn.Velocity = (next - _pawn.Position) / (float)delta;
        _pawn.MoveAndSlide();
        var clamped = _pawn.Position.Clamp(min, max);
        if (clamped != _pawn.Position)
            _pawn.Position = clamped;
    }

    internal void Attack(GameClient client) =>
        client.TryQueueAction(_map.PrimaryAttack, [_facing], out _);

    internal void Interact(GameClient client, Action<string> notice)
    {
        if (!_spawned || _vaultAction != 0)
            return;
        var feet = _pawn.Position;
        var vaults = _map.Vaults ?? [];
        for (var i = 0; i < vaults.Length; i++)
        {
            if (feet.DistanceSquaredTo(ToVector(vaults[i].Key)) > 1.6f * 1.6f &&
                feet.DistanceSquaredTo(ToVector(vaults[i].Chest)) > 1.6f * 1.6f)
                continue;
            Span<byte> payload = stackalloc byte[4];
            BinaryPrimitives.WriteInt32LittleEndian(payload, i);
            client.TryQueueAction(2, payload, out _vaultAction);
            return;
        }
        notice("靠近钥匙或宝箱后按 E。");
    }

    private void UpdateOthers(GameClient client)
    {
        _visible.Clear();
        foreach (var state in client.LatestActors)
        {
            if (state.Id == client.ActorId)
                continue;
            _visible.Add(state.Id);
            if (!_others.TryGetValue(state.Id, out var node))
            {
                node = ActorMesh(state.Id >= 1u << 31 ? new Color("#a45776") : new Color("#6ed3dd"));
                _others.Add(state.Id, node);
                AddChild(node);
            }
            node.Visible = state.Health > 0;
            var feet = client.TryRenderRemote(state.Id, out var sample)
                ? new Vector3((float)sample.X, (float)sample.Y, (float)sample.Z) / 1000
                : new Vector3(state.Position.X, state.Position.Y, state.Position.Z) / 1000;
            node.Position = feet + Vector3.Up * (_map.Body.Height / 2000f);
        }
        foreach (var id in _others.Keys.ToArray())
        {
            if (!_visible.Contains(id))
            {
                _others[id].QueueFree();
                _others.Remove(id);
            }
        }
    }

    private MeshInstance3D ActorMesh(Color color, bool capsule = false)
    {
        var height = _map.Body.Height / 1000f;
        var radius = _map.Body.Radius / 1000f;
        return new MeshInstance3D
        {
            Position = Vector3.Up * (height / 2),
            Mesh = capsule ? new CapsuleMesh { Radius = radius, Height = height } :
                new CylinderMesh { TopRadius = radius, BottomRadius = radius, Height = height },
            MaterialOverride = new StandardMaterial3D { AlbedoColor = color, Roughness = 0.72f },
        };
    }

    private void AcceptDirectory()
    {
        if (_directory is not { IsCompleted: true } complete)
            return;
        _directory = null;
        try
        {
            var directory = complete.GetAwaiter().GetResult();
            _terrain = new SpatialSceneStream(_scenes, _map, directory);
            _environment.FogMode = Godot.Environment.FogModeEnum.Depth;
            _environment.FogLightColor = _environment.BackgroundColor;
            _environment.FogDepthBegin = directory.Terrain.FogStart / 1000f;
            _environment.FogDepthEnd = directory.Terrain.FogEnd / 1000f;
            _environment.FogDensity = 1.0f;
            _environment.FogEnabled = true;
            _camera.Far = Math.Max(60, _environment.FogDepthEnd + 20);
        }
        catch (Exception error) when (error is HttpRequestException or IOException or InvalidDataException or BackendException or
            EntryPointNotFoundException or DllNotFoundException or InvalidOperationException)
        {
            _lastError = $"无法读取云桥场景目录。{error.Message}";
        }
    }

    internal void Stop()
    {
        if (_closing)
            return;
        _closing = true;
        _enabled = false;
        _stop.Cancel();
        _camera.Current = false;
        Hide();
        _terrain?.Stop();
    }

    public override void _Process(double delta)
    {
        if (!_closing)
            return;
        _terrain?.Update(default, default, 0);
        if (_terrain?.Finished != false)
            QueueFree();
    }

    public override void _ExitTree()
    {
        _stop.Cancel();
        _stop.Dispose();
        _terrain?.Dispose();
    }

    private void SnapCamera()
    {
        _cameraArea = null;
        var target = _pawn.Position + Vector3.Up * 0.9f;
        _camera.Position = target + CameraOffset;
        _camera.LookAt(target);
    }

    private void UpdateCamera(double delta)
    {
        var target = _pawn.Position + Vector3.Up * 0.9f;
        var area = _terrain?.CurrentArea;
        var position = target + CameraOffset;
        if (area is not null)
        {
            var min = ToVector(area.Bounds.Min);
            var max = ToVector(area.Bounds.Max);
            var margin = ((max - min) * 0.25f).Min(Vector3.One * 0.25f);
            position = (target + new Vector3(2.2f, 1.5f, 2.8f)).Clamp(min + margin, max - margin);
        }
        _camera.Position = area?.Id == _cameraArea
            ? _camera.Position.Lerp(position, (float)(1 - Math.Exp(-10 * delta))) : position;
        _cameraArea = area?.Id;
        if (!_camera.Position.IsEqualApprox(target))
            _camera.LookAt(target);
    }

    private static Position ToPosition(Vector3 value) => new(Mathf.RoundToInt(value.X * 1000), Mathf.RoundToInt(value.Z * 1000))
    {
        Y = Mathf.RoundToInt(value.Y * 1000),
    };

    private static Vector3 ToVector(ScenePoint point) => new Vector3(point.X, point.Y, point.Z) / 1000;
}
