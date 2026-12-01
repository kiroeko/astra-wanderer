using Astra.Network;
using Godot;

namespace Astra.Game;

public partial class ArenaClient
{
    private readonly Dictionary<uint, ArenaFighter> _expeditionFighters = new();
    private readonly HashSet<uint> _expeditionVisible = new();
    private readonly List<uint> _expeditionDeparted = new();
    private uint _expeditionTarget;

    private bool IsExpedition => _managedGrant?.Map is { Spatial: null } || _managedGrant?.Room.Mode == "expedition";

    private void ResetExpedition()
    {
        foreach (var fighter in _expeditionFighters.Values)
            fighter.QueueFree();
        _expeditionFighters.Clear();
        _expeditionTarget = 0;
        ResetExpeditionBow();
        _dummy.Visible = !IsExpedition;
        _ground.SetExpedition(IsExpedition, _managedGrant?.Map);
        ResetExplorationInteraction();
    }

    private void UpdateExpedition(GameClient client, RenderActor local, bool respawned)
    {
        _expeditionVisible.Clear();
        _expeditionDeparted.Clear();
        var playerCount = 1;
        var nearestDistance = double.PositiveInfinity;
        ActorState? target = null;
        ArenaFighter? spectated = null;
        foreach (var state in client.LatestActors)
        {
            if (state.Id == client.ActorId)
                continue;
            _expeditionVisible.Add(state.Id);
            var enemy = state.Id >= DummyId;
            var added = !_expeditionFighters.TryGetValue(state.Id, out var fighter);
            if (added)
            {
                fighter = (ArenaFighter)(enemy ? _dummy : _teammate).Duplicate();
                fighter.Name = $"Actor{state.Id}";
                if (!enemy)
                    fighter.GetNode<Label>("Name").Text = "同行者";
                _player.GetParent().AddChild(fighter);
                fighter.Show();
                _expeditionFighters.Add(state.Id, fighter);
            }
            ApplyRemote(fighter!, state, added);

            if (!enemy)
            {
                if (!state.Withdrawing)
                {
                    playerCount++;
                    if (state.Health > 0 && spectated is null)
                        spectated = fighter;
                }
                continue;
            }
            if (state.Health <= 0)
                continue;
            var distance = fighter!.Position.DistanceSquaredTo(_player.Position);
            if (distance < nearestDistance)
            {
                nearestDistance = distance;
                target = state;
            }
        }

        foreach (var actor in _expeditionFighters.Keys)
        {
            if (!_expeditionVisible.Contains(actor))
                _expeditionDeparted.Add(actor);
        }
        foreach (var actor in _expeditionDeparted)
        {
            _expeditionFighters[actor].QueueFree();
            _expeditionFighters.Remove(actor);
        }

        _expeditionTarget = target?.Id ?? 0;
        _hud.SetExpeditionTarget(target);
        _sessionFinished = local.State.Health <= 0;
        var awaitingSwitch = local.State.AwaitingFormationSwitch;
        var outcome = awaitingSwitch ? "正在切换角色…" : _restartPending ? "正在返回营地…" : "队伍已倒下";
        if (_dungeonRun is { } run)
        {
            var failed = run.Phase == "failed";
            var preparing = run.Phase == "preparing";
            _sessionFinished |= failed || preparing;
            var pending = _requestingDungeonRetry || _paidDungeonRetry == run.Attempt;
            outcome = pending || preparing && run.Attempt > 1 ? "正在准备再战…" :
                preparing ? (_managedGrant?.Room.Capacity > 1 ? "等待队友进入…" : "正在准备挑战…") : failed ? "挑战失败" :
                awaitingSwitch ? "正在切换角色…" : run.Phase == "reviving" ? "等待复活效果结算…" : "队伍已倒下 · 观战";
            _hud.UpdateOutcome(_sessionFinished ? outcome : null, failed && (run.Retry is not null || pending), pending, "再战  [R]");
        }
        else
        {
            _hud.UpdateOutcome(_sessionFinished ? outcome : null, _sessionFinished && !awaitingSwitch, _restartPending);
        }
        var focus = _sessionFinished && !awaitingSwitch && _dungeonRun is { Phase: not ("failed" or "preparing") }
            ? spectated?.Position ?? _player.Position
            : _player.Position;
        _camera.Position = focus - new Vector2(0, 20);
        if (respawned)
            _camera.ResetSmoothing();
        _hud.UpdateRoomStatus(client.RoundTripMilliseconds, playerCount);
        _hud.SetMeleeEnabled(!_sessionFinished && _expeditionTarget != 0 && CanQueueMelee(client, local.State));
        _hud.SetBuffEnabled(!_sessionFinished && _pendingBuff == 0);
    }
}
