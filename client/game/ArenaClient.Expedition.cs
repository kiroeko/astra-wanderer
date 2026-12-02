using Astra.Network;
using Godot;

namespace Astra.Game;

public partial class ArenaClient
{
    private readonly Dictionary<uint, ArenaFighter> _expeditionFighters = new();
    private readonly HashSet<uint> _expeditionVisible = new();
    private readonly List<uint> _expeditionDeparted = new();
    private uint _expeditionTarget;
    private BackendDungeonRun? _dungeonRun;

    private bool IsExpedition => _managedGrant?.Map is { Spatial: null } || _managedGrant?.Room.Mode == "expedition";
    private bool InDungeon => _dungeonRun is not null || _managedGrant is { } grant && _lobby.IsDungeon(grant);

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

        var target = CombatPreview.SelectMeleeTarget(local.State, SampleWorldPosition(local), client.LatestActors,
            DummyId, CanReachInteraction);
        _expeditionTarget = target?.Id ?? 0;
        _hud.SetExpeditionTarget(target);
        _sessionFinished = local.State.Health <= 0;
        var awaitingSwitch = local.State.AwaitingFormationSwitch;
        var outcome = awaitingSwitch ? "正在切换角色…" : _restartPending ? "正在返回营地…" : "队伍已倒下";
        var phase = _dungeonRun?.Phase;
        if (InDungeon)
        {
            var failed = phase == "failed";
            var preparing = phase == "preparing";
            var returning = phase == "returning";
            _sessionFinished |= failed || preparing || returning;
            outcome = phase switch
            {
                "preparing" => _managedGrant?.Room.Capacity > 1 ? "等待队友进入…" : "正在准备挑战…",
                "failed" => "挑战失败",
                "returning" => "正在返回世界…",
                _ => awaitingSwitch ? "正在切换角色…" : "队伍已倒下 · 观战",
            };
            _hud.UpdateOutcome(_sessionFinished ? outcome : null, failed, _traversing, failed ? "确定" : null);
        }
        else
        {
            _hud.UpdateOutcome(_sessionFinished ? outcome : null, _sessionFinished && !awaitingSwitch, _restartPending);
        }
        var focus = _sessionFinished && !awaitingSwitch && InDungeon && phase is not ("failed" or "preparing" or "returning")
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
