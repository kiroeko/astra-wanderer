using Astra.Network;
using Godot;

namespace Astra.Game;

public partial class ArenaFighter : Node2D
{
    [Export] public Font DamageFont { get; set; } = null!;
    [Export] public bool Player { get; set; }
    [Export] public bool Teammate { get; set; }

    private static readonly string[] Directions = ["s", "sw", "w", "nw", "n", "ne", "e", "se"];
    private const float StrikeDuration = 0.22f;
    private const float DamageDuration = 0.65f;
    private const uint AttackBuffStatus = 1;
    private AnimatedSprite2D _sprite = null!;
    private readonly List<DamageNumber> _damage = new(4);
    private Vector2 _facing = Vector2.Down;
    private int _direction;
    private bool _alive = true;
    private bool _moving;
    private float _phase;
    private float _windup;
    private ulong _predictedWindup;
    private ulong _windupAuthorityTick;
    private Action? _traceWindupDraw;
    private float _strike;
    private float _hurt;
    private bool _attackBuff;

    public override void _Ready()
    {
        _sprite = GetNode<AnimatedSprite2D>("Sprite");
        _sprite.Play("idle_s");
    }

    internal void ResetTo(Vector2 position)
    {
        Position = position;
        _alive = true;
        _moving = false;
        _facing = Vector2.Down;
        _direction = 0;
        _windup = _strike = _hurt = 0;
        _traceWindupDraw = null;
        ClearPredictedWindup();
        _attackBuff = false;
        _damage.Clear();
    }

    internal void ApplyState(RenderActor actor, Vector2 position, ulong renderTick, Vector2? input = null)
    {
        var travel = position - Position;
        Position = position;
        _alive = actor.State.Health > 0;
        _attackBuff = _alive && actor.State.TryGetStatus(AttackBuffStatus, out var buff) && buff.IsActiveAt(renderTick);
        _moving = _alive && travel.LengthSquared() > 0.015f;
        if (!_alive)
        {
            _windup = _strike = 0;
            _traceWindupDraw = null;
            ClearPredictedWindup();
        }
        if (IsWindingUp || _strike > 0)
            return;
        if (input is { } direction && direction != Vector2.Zero)
            Face(direction);
        else if (input is null && _moving)
            Face(travel);
    }

    internal void WindupAt(Vector2 target)
    {
        Face(target - Position);
        _windup = 0.23f;
        _strike = 0;
        _traceWindupDraw = null;
    }

    internal void TraceNextWindupDraw(Action record) => _traceWindupDraw = record;

    internal void PredictWindupAt(ulong sequence, Vector2 target)
    {
        ClearPredictedWindup();
        WindupAt(target);
        _predictedWindup = sequence;
    }

    internal void ConfirmPredictedWindup(ulong sequence, ulong tick, Vector2? target = null)
    {
        if (_predictedWindup != sequence)
            return;
        _windupAuthorityTick = tick;
        if (target is { } position)
            Face(position - Position);
    }

    internal void CancelPredictedWindup(ulong sequence)
    {
        if (_predictedWindup == sequence)
            ClearPredictedWindup();
    }

    internal void SyncPredictedWindup(ActorState state, ulong snapshotTick)
    {
        if (_windupAuthorityTick != 0 && snapshotTick >= _windupAuthorityTick && state.AttackImpactTick == 0)
            ClearPredictedWindup();
    }

    internal void ClearPredictedWindup()
    {
        if (_predictedWindup != 0)
        {
            _windup = 0;
            _traceWindupDraw = null;
        }
        _predictedWindup = _windupAuthorityTick = 0;
    }

    internal void StrikeAt(Vector2 target)
    {
        Face(target - Position);
        _windup = 0;
        _traceWindupDraw = null;
        ClearPredictedWindup();
        _strike = StrikeDuration;
    }

    internal void ShowDamage(int value)
    {
        _hurt = 0.16f;
        if (_damage.Count == 4)
            _damage.RemoveAt(0);
        _damage.Add(new DamageNumber(value, 0, (_damage.Count % 2 == 0 ? -1 : 1) * 9));
    }

    private void Face(Vector2 direction)
    {
        if (direction.LengthSquared() < 0.001f)
            return;
        _facing = direction.Normalized();
        var angle = Mathf.Atan2(-direction.X, direction.Y);
        _direction = (Mathf.RoundToInt(angle / Mathf.Tau * 8) + 8) % 8;
    }

    internal bool IsWindingUp => _predictedWindup != 0 || _windup > 0;

    public override void _Process(double delta)
    {
        var dt = (float)delta;
        _windup = Mathf.Max(0, _windup - dt);
        _strike = Mathf.Max(0, _strike - dt);
        _hurt = Mathf.Max(0, _hurt - dt);
        for (var i = _damage.Count - 1; i >= 0; i--)
        {
            var number = _damage[i];
            if (number.Age + dt >= DamageDuration)
                _damage.RemoveAt(i);
            else
                _damage[i] = number with { Age = number.Age + dt };
        }

        _phase = _moving ? _phase + dt : 0;
        var direction = Directions[_direction];
        var walk = $"walk_{direction}";
        var hasWalk = _moving && _sprite.SpriteFrames.HasAnimation(walk);
        var pose = hasWalk ? walk : $"idle_{direction}";
        if (!_sprite.SpriteFrames.HasAnimation(pose))
            pose = "idle_s";
        if (_sprite.Animation != pose)
            _sprite.Play(pose);

        var bob = _moving && !hasWalk ? (1 - Mathf.Cos(_phase * 19)) * 1.35f : 0;
        var lunge = _strike > 0 ? 7 * Mathf.Sin(_strike / StrikeDuration * Mathf.Pi) : 0;
        _sprite.Position = _alive ? new Vector2(0, -bob) + _facing * lunge : Vector2.Zero;
        _sprite.Rotation = _alive ? -_facing.X * (IsWindingUp ? 0.065f : 0) : -0.17f;
        _sprite.Modulate = !_alive ? new Color(0.72f, 0.74f, 0.73f, 0.78f) :
            _hurt > 0 ? new Color(1.32f, 0.72f, 0.68f) :
            Teammate ? new Color(0.84f, 0.97f, 1f) : Colors.White;
        QueueRedraw();
    }

    public override void _Draw()
    {
        DrawSetTransform(Vector2.Zero, 0, new Vector2(1, 0.35f));
        DrawCircle(Vector2.Zero, 24, new Color(0.14f, 0.15f, 0.11f, 0.22f), antialiased: true);
        if ((Player || Teammate) && _alive)
        {
            var ring = Player ? new Color(0.19f, 0.46f, 0.5f, 0.67f) : new Color(0.71f, 0.47f, 0.18f, 0.85f);
            DrawArc(Vector2.Zero, 29, 0, Mathf.Tau, 48, ring, 2, true);
        }
        if (_attackBuff)
        {
            DrawArc(Vector2.Zero, 35, 0, Mathf.Tau, 58, new Color(1, 0.81f, 0.37f, 0.86f), 3, true);
        }
        DrawSetTransform(Vector2.Zero);

        var angle = _facing.Angle();
        if (IsWindingUp)
        {
            DrawArc(new Vector2(0, -13), 44, angle - 0.49f, angle + 0.49f, 18,
                new Color(0.99f, 0.78f, 0.45f, 0.8f), 2, true);
            if (_traceWindupDraw is { } record)
            {
                _traceWindupDraw = null;
                record();
            }
        }
        if (_strike > 0)
        {
            var remaining = _strike / StrikeDuration;
            var center = new Vector2(0, -19);
            var tint = Player || Teammate ? new Color(0.3f, 0.8f, 0.85f, remaining) : new Color(0.9f, 0.45f, 0.29f, remaining);
            var radius = 49 + (1 - remaining) * 18;
            DrawArc(center, radius, angle - 0.93f, angle + 0.88f, 28, tint, 7 * remaining + 1, true);
            DrawArc(center, radius + 2, angle - 0.76f, angle + 0.63f, 24,
                new Color(1, 0.98f, 0.8f, remaining), 2.4f, true);
        }
        foreach (var number in _damage)
        {
            var age = number.Age / DamageDuration;
            var text = number.Value.ToString();
            var width = DamageFont.GetStringSize(text, fontSize: 25).X;
            var origin = new Vector2(number.Side - width / 2, -104 - 34 * age);
            var alpha = Mathf.Clamp((1 - age) * 2, 0, 1);
            DrawStringOutline(DamageFont, origin, text, fontSize: 25, size: 6,
                modulate: new Color(0.2f, 0.12f, 0.11f, alpha));
            DrawString(DamageFont, origin, text, fontSize: 25, modulate: new Color(1, 0.9f, 0.66f, alpha));
        }
    }

    private readonly record struct DamageNumber(int Value, float Age, float Side);
}
