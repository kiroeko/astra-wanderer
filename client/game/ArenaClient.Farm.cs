using System.Globalization;
using System.Net;
using Astra.Network;

namespace Astra.Game;

public partial class ArenaClient
{
    private const string FarmPlotCollection = "farm.plot";
    private const string FarmInstructions = "空地可播种。成熟后由播种的角色收获。";
    private readonly FarmCrop?[] _farmCrops = new FarmCrop?[6];
    private ulong _farmRecordTick;
    private long _farmClock;
    private bool _farmBusy, _farmDirty;
    private (int Plot, string Operation, string Request)? _farmPending;
    private string _farmMessage = FarmInstructions;
    private string? _farmActivity;
    private DateTimeOffset _farmActivityUntil;

    private bool IsFarm => _managedGrant?.Room.Mode == "farm";

    private void ResetFarm()
    {
        Array.Clear(_farmCrops);
        _farmRecordTick = _client?.RecordsTick ?? 0;
        _farmBusy = false;
        _farmDirty = true;
        _farmPending = null;
        _farmMessage = FarmInstructions;
        _farmActivity = null;
    }

    private void UpdateFarm()
    {
        var client = _client!;
        var character = _managedGrant!.CharacterId;
        var now = DateTimeOffset.UtcNow;
        if (_farmActivity != null && now >= _farmActivityUntil)
        {
            _farmActivity = null;
            _farmDirty = true;
        }
        foreach (var effect in client.Events)
        foreach (var change in FarmPlotChange.Read(effect))
        {
            _farmActivity = change.Operation == FarmPlotOperation.Planted
                ? $"地块 {change.Plot} 已播种" : $"地块 {change.Plot} 已收获";
            _farmActivityUntil = now.AddSeconds(3);
            _farmDirty = true;
        }
        if (_farmRecordTick != client.RecordsTick || _farmDirty)
        {
            for (var index = 0; index < _farmCrops.Length; index++)
            {
                var key = new RoomRecordKey(FarmPlotCollection, (index + 1).ToString(CultureInfo.InvariantCulture));
                _farmCrops[index] = client.Records.TryGetValue(key, out var value) ? FarmCrop.FromRecord(value.Span) : null;
            }
            _farmRecordTick = client.RecordsTick;
        }
        else if (_farmClock == now.ToUnixTimeSeconds())
            return;

        _farmDirty = false;
        _farmClock = now.ToUnixTimeSeconds();
        _hud.SetFarmStatus(_farmActivity is { } recent ? $"{_farmMessage}　{recent}" : _farmMessage);
        for (var index = 0; index < _farmCrops.Length; index++)
        {
            var crop = _farmCrops[index];
            var own = crop is not null && crop.Planter == character;
            var remaining = crop is not null ? (long)Math.Ceiling((crop.ReadyAt - now).TotalSeconds) : 0;
            var text = crop is null ? "播种" : !own ? "队友的作物" : remaining > 0 ? $"生长中 · {remaining}s" : "收获";
            var enabled = !_farmBusy && (crop is null || own);
            if (_farmPending is { } pending)
            {
                enabled = !_farmBusy && index == pending.Plot;
                if (index == pending.Plot)
                    text = _farmBusy ? "处理中…" : "重试";
            }
            _hud.UpdateFarmPlot(index, $"地块 {index + 1}\n{text}", enabled);
        }
    }

    private async void TendFarm(int index)
    {
        if (_farmBusy || !IsFarm || _client?.State != ClientState.Active || _managedGrant is not { } grant)
            return;
        if (_farmPending is { } waiting && waiting.Plot != index)
            return;
        var crop = _farmCrops[index];
        var operation = crop is null ? "plant" : "harvest";
        var action = _farmPending ?? (index, operation, Guid.NewGuid().ToString("N"));
        _farmPending = action;
        _farmBusy = _farmDirty = true;
        try
        {
            var receipt = await _lobby.TendFarmAsync(grant, (index + 1).ToString(CultureInfo.InvariantCulture), action.Operation, action.Request);
            if (_exiting || _leaving || !ReferenceEquals(grant, _managedGrant))
                return;
            _farmPending = null;
            _farmMessage = receipt.Reward is { } reward ? $"已收获萝卜 ×{reward.Quantity}。" : "播种成功。";
        }
        catch (Exception error) when (BackendLobby.IsBackendError(error))
        {
            if (_exiting || _leaving || !ReferenceEquals(grant, _managedGrant))
                return;
            if (error is BackendException { Status: HttpStatusCode.Conflict or HttpStatusCode.Forbidden or HttpStatusCode.BadRequest })
                _farmPending = null;
            _farmMessage = error is BackendException { Status: HttpStatusCode.Conflict } && operation == "harvest"
                ? "作物还没成熟，或已经收获。" : BackendLobby.Describe(error);
        }
        finally
        {
            if (!_exiting && ReferenceEquals(grant, _managedGrant))
            {
                _farmBusy = false;
                _farmDirty = true;
            }
        }
    }
}
