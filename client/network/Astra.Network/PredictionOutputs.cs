using System.Runtime.InteropServices;
using Astra.Network.Wire;

namespace Astra.Network;

public enum PredictionStream { Action = 1, Step = 2 }

/// <summary>The seat, input and output ordinal that produced an object or effect in the current room.</summary>
public readonly record struct PredictionOrigin(uint ActorId, PredictionStream Stream, ulong Sequence, uint Ordinal)
{
    internal static PredictionOrigin? Read(Wire.PredictionOrigin? origin)
    {
        if (origin is null)
            return null;
        var stream = (PredictionStream)origin.Stream;
        if (origin.ActorId == 0 || origin.Sequence == 0 || stream is not (PredictionStream.Action or PredictionStream.Step))
            throw new InvalidDataException("Invalid prediction origin.");
        return new(origin.ActorId, stream, origin.Sequence, origin.Ordinal);
    }
}

public enum PredictionOutputStatus { Pending, Confirmed, Rejected, Expired, Uncertain, Removed }

/// <summary>A change to a locally predicted entity. ActorId identifies its matched authoritative actor.</summary>
public readonly record struct SpawnPrediction(ulong Handle, PredictionOrigin Origin, PredictionOutputStatus Status, uint ActorId);

/// <summary>A change to an effect played locally before its authoritative notice arrives.</summary>
public readonly record struct EffectPrediction(PredictionOrigin Origin, PredictionOutputStatus Status);

internal sealed class PredictionOutputs(int historyTicks)
{
    private const int MaxSpawns = 1024, MaxEffects = 1024, MaxReceivedEffects = 4096;
    private readonly Dictionary<PredictionOrigin, Spawn> _spawns = [];
    private readonly Dictionary<PredictionOrigin, Effect> _effects = [];
    private readonly HashSet<PredictionOrigin> _visible = [];
    private readonly Dictionary<uint, ulong> _handles = [];
    private readonly HashSet<PredictionOrigin> _receivedEffects = [];
    private readonly Queue<(PredictionOrigin Origin, ulong Deadline)> _receivedOrder = [];
    private readonly Queue<Change> _changes = [];
    private readonly List<WorldNotice> _presentation = [];
    private ulong _epoch, _tick, _nextHandle;
    private uint _actor;

    internal ReadOnlySpan<WorldNotice> Presentation => CollectionsMarshal.AsSpan(_presentation);
    internal void ClearPresentation() => _presentation.Clear();
    internal bool TryDequeue(out Change change) => _changes.TryDequeue(out change);
    internal bool TryGetSpawn(uint actorId, out ulong handle) => _handles.TryGetValue(actorId, out handle);

    internal void Begin(ulong epoch, uint actor)
    {
        if (_epoch == epoch && _actor == actor)
            return;
        Reset();
        (_epoch, _actor) = (epoch, actor);
    }

    internal bool TrySpawn(PredictionOrigin origin, bool canStart, out ulong handle)
    {
        handle = 0;
        if (!IsLocal(origin))
            return false;
        if (_spawns.TryGetValue(origin, out var existing))
        {
            if (existing.Status is PredictionOutputStatus.Pending or PredictionOutputStatus.Uncertain or PredictionOutputStatus.Confirmed)
                handle = existing.Handle;
            return false;
        }
        if (!canStart || _visible.Contains(origin) || _spawns.Count >= MaxSpawns || _nextHandle == ulong.MaxValue)
            return false;
        handle = ++_nextHandle;
        SetSpawn(origin, new(handle, PredictionOutputStatus.Pending, 0, Deadline));
        return true;
    }

    internal bool TryEffect(PredictionOrigin origin, bool canStart)
    {
        if (!canStart || !IsLocal(origin) || _effects.Count >= MaxEffects || _effects.ContainsKey(origin) || _receivedEffects.Contains(origin))
            return false;
        SetEffect(origin, PredictionOutputStatus.Pending);
        return true;
    }

    internal void ObserveActors(ReadOnlySpan<ActorState> actors, ulong tick)
    {
        _tick = Math.Max(_tick, tick);
        _visible.Clear();
        _handles.Clear();
        foreach (var actor in actors)
        {
            if (actor.Origin is not { } origin || !IsLocal(origin))
                continue;
            _visible.Add(origin);
            if (!_spawns.TryGetValue(origin, out var spawn) || spawn.Status is PredictionOutputStatus.Rejected or PredictionOutputStatus.Expired)
                continue;
            _handles.Add(actor.Id, spawn.Handle);
            if (spawn.Status != PredictionOutputStatus.Confirmed || spawn.ActorId != actor.Id)
                SetSpawn(origin, spawn with { Status = PredictionOutputStatus.Confirmed, ActorId = actor.Id });
        }
        foreach (var (origin, spawn) in _spawns)
            if (spawn.Status == PredictionOutputStatus.Confirmed && !_visible.Contains(origin))
                SetSpawn(origin, spawn with { Status = PredictionOutputStatus.Removed, Deadline = Deadline });
    }

    internal void ObserveEffects(ReadOnlySpan<WorldNotice> notices)
    {
        foreach (var notice in notices)
        {
            if (notice.Origin is not { } origin)
            {
                _presentation.Add(notice);
                continue;
            }
            if (!_receivedEffects.Add(origin))
                continue;
            _receivedOrder.Enqueue((origin, Deadline));
            if (_receivedOrder.Count > MaxReceivedEffects)
                _receivedEffects.Remove(_receivedOrder.Dequeue().Origin);
            if (IsLocal(origin) && _effects.TryGetValue(origin, out var effect))
            {
                if (effect.Status is PredictionOutputStatus.Pending or PredictionOutputStatus.Uncertain)
                    SetEffect(origin, PredictionOutputStatus.Confirmed);
                continue;
            }
            _presentation.Add(notice);
        }
    }

    internal void ObserveReceipt(ulong sequence, ResultCode code)
    {
        var status = code switch
        {
            ResultCode.Rejected => PredictionOutputStatus.Rejected,
            ResultCode.Expired => PredictionOutputStatus.Expired,
            ResultCode.AlreadyProcessed => PredictionOutputStatus.Uncertain,
            _ => PredictionOutputStatus.Pending,
        };
        if (status == PredictionOutputStatus.Pending)
            return;
        foreach (var (origin, spawn) in _spawns)
            if (origin.Stream == PredictionStream.Action && origin.Sequence == sequence && spawn.Status == PredictionOutputStatus.Pending)
                SetSpawn(origin, spawn with { Status = status, Deadline = Deadline });
        foreach (var (origin, effect) in _effects)
            if (origin.Stream == PredictionStream.Action && origin.Sequence == sequence && effect.Status == PredictionOutputStatus.Pending)
                SetEffect(origin, status);
    }

    internal void Advance(ulong tick, Func<PredictionOrigin, bool> pendingInput)
    {
        _tick = Math.Max(_tick, tick);
        foreach (var (origin, spawn) in _spawns)
        {
            if (spawn.Status == PredictionOutputStatus.Confirmed || spawn.Deadline > _tick)
                continue;
            if (spawn.Status is PredictionOutputStatus.Pending or PredictionOutputStatus.Uncertain)
                SetSpawn(origin, spawn with { Status = PredictionOutputStatus.Expired, Deadline = Deadline });
            else if (!pendingInput(origin))
                _spawns.Remove(origin);
        }
        foreach (var (origin, effect) in _effects)
        {
            if (effect.Deadline > _tick)
                continue;
            if (effect.Status is PredictionOutputStatus.Pending or PredictionOutputStatus.Uncertain)
                SetEffect(origin, PredictionOutputStatus.Expired);
            else if (!pendingInput(origin))
                _effects.Remove(origin);
        }
        while (_receivedOrder.TryPeek(out var received) && received.Deadline <= _tick)
            _receivedEffects.Remove(_receivedOrder.Dequeue().Origin);
    }

    internal void Reset()
    {
        _changes.Clear();
        foreach (var (origin, spawn) in _spawns)
            if (spawn.Status is PredictionOutputStatus.Pending or PredictionOutputStatus.Uncertain or PredictionOutputStatus.Confirmed)
                _changes.Enqueue(new(origin, PredictionOutputStatus.Removed, spawn.Handle, spawn.ActorId));
        foreach (var (origin, effect) in _effects)
            if (effect.Status is PredictionOutputStatus.Pending or PredictionOutputStatus.Uncertain)
                _changes.Enqueue(new(origin, PredictionOutputStatus.Removed));
        _spawns.Clear();
        _effects.Clear();
        _visible.Clear();
        _handles.Clear();
        _receivedEffects.Clear();
        _receivedOrder.Clear();
        ClearPresentation();
        (_epoch, _tick, _actor) = (0, 0, 0);
    }

    private bool IsLocal(PredictionOrigin origin) => _actor != 0 && origin.ActorId == _actor;
    private ulong Deadline => _tick + (ulong)historyTicks;

    private void SetSpawn(PredictionOrigin origin, Spawn spawn)
    {
        _spawns[origin] = spawn;
        _changes.Enqueue(new(origin, spawn.Status, spawn.Handle, spawn.ActorId));
    }

    private void SetEffect(PredictionOrigin origin, PredictionOutputStatus status)
    {
        _effects[origin] = new(status, Deadline);
        _changes.Enqueue(new(origin, status));
    }

    private readonly record struct Spawn(ulong Handle, PredictionOutputStatus Status, uint ActorId, ulong Deadline);
    private readonly record struct Effect(PredictionOutputStatus Status, ulong Deadline);
    internal readonly record struct Change(PredictionOrigin Origin, PredictionOutputStatus Status, ulong Handle = 0, uint ActorId = 0);
}
