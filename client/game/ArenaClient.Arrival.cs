using Astra.Network;
using Godot;

namespace Astra.Game;

public partial class ArenaClient
{
    private const double ArrivalDuration = 2.6;
    private bool _showingArrival;
    private double _arrivalElapsed;
    private double _questRetry;
    private bool _questRequest;
    private Vector2 _gameZoom;

    private void BeginWorldArrival()
    {
        _gameZoom = _camera.Zoom;
        _arrivalElapsed = 0;
        _showingArrival = true;
    }

    private void UpdateWorldArrival(double delta)
    {
        if (_lobby.Visible || _client?.TryRenderLocal(out var local) != true || _managedGrant is not { } grant ||
            _lobby.StartingQuest(grant) is not { Current: { } step } quest)
            return;

        _questRetry = Math.Max(0, _questRetry - delta);
        if (step.Reach is { } goal)
        {
            _ground.SetQuestGoal(goal);
            var x = local.State.Position.X - goal.Position.X;
            var z = local.State.Position.Z - goal.Position.Z;
            if ((long)x * x + (long)z * z <= (long)goal.Radius * goal.Radius)
                TryStartingQuestUpdate(grant, beginDialogue: false);
            else
                _hud.ShowFeedback($"{quest.Name} · {step.Text}");
            return;
        }

        if (!_showingArrival)
            return;
        if (!quest.Playing)
        {
            TryStartingQuestUpdate(grant, beginDialogue: true);
            return;
        }
        _arrivalElapsed += delta;
        var t = (float)Math.Clamp(_arrivalElapsed / ArrivalDuration, 0, 1);
        var blend = t * t * (3 - 2 * t);
        _camera.Zoom = (_gameZoom * 0.52f).Lerp(_gameZoom, blend);
        _camera.Position += new Vector2(0, -95) * (1 - blend);
        if (_arrivalElapsed < ArrivalDuration)
            return;

        TryStartingQuestUpdate(grant, beginDialogue: false);
    }

    private async void TryStartingQuestUpdate(BackendGrant grant, bool beginDialogue)
    {
        if (_questRequest || _questRetry > 0)
            return;
        _questRequest = true;
        try
        {
            var quest = await _lobby.UpdateStartingQuestAsync(grant, beginDialogue);
            if (quest is not null && ReferenceEquals(grant, _managedGrant) && !beginDialogue)
            {
                ResetWorldArrival();
                if (_lobby.StartingQuest(grant) is null)
                {
                    _ground.SetQuestGoal(null);
                    var feedback = "新手教程已完成，可以自由探索";
                    if (quest.RewardReceipt is { } reward)
                    {
                        var items = reward.Items?.Select(item => $"{item.Key} × {item.Quantity}") ?? [];
                        var currencies = reward.Currencies?.OrderBy(entry => entry.Key)
                            .Select(entry => $"{entry.Key} × {entry.Value}") ?? [];
                        feedback += $" · 获得 {string.Join("、", items.Concat(currencies))}";
                    }
                    _hud.ShowFeedback(feedback);
                }
            }
        }
        finally
        {
            _questRequest = false;
            _questRetry = 0.3;
        }
    }

    private void ResetWorldArrival()
    {
        if (!_showingArrival)
            return;
        _camera.Zoom = _gameZoom;
        _showingArrival = false;
    }
}
