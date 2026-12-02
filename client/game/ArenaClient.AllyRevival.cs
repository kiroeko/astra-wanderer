using System.Buffers.Binary;
using Astra.Network;
using Astra.Network.Wire;

namespace Astra.Game;

public partial class ArenaClient
{
    private void QueueAllyRevival()
    {
        if (!IsExpedition || _sessionFinished || _client is not { State: ClientState.Active } client ||
            !client.TryRenderLocal(out var local) || local.State.Health <= 0)
            return;
        uint target = 0;
        var distance = long.MaxValue;
        foreach (var actor in client.LatestActors)
        {
            if (actor.Id >= DummyId || actor.Id == local.State.Id || actor.Health != 0)
                continue;
            var next = DistanceSquared(local.State.Position, actor.Position);
            if (next < distance)
            {
                distance = next;
                target = actor.Id;
            }
        }
        if (target == 0)
            return;
        var payload = new byte[8];
        BinaryPrimitives.WriteUInt32LittleEndian(payload, local.State.MotionRevision);
        BinaryPrimitives.WriteUInt32LittleEndian(payload.AsSpan(4), target);
        _hud.ShowFeedback("正在施放复活技能…");
        _ = SendAllyRevivalAsync(client, payload);
    }

    private async Task SendAllyRevivalAsync(GameClient client, byte[] payload)
    {
        try
        {
            var receipt = await client.RequestAsync(6, payload, TimeSpan.FromSeconds(3));
            if (!_exiting && ReferenceEquals(client, _client))
                _hud.ShowFeedback(receipt.Code == ResultCode.Applied ? "复活技能已触发" : "当前角色无法复活该目标");
        }
        catch (Exception error) when (error is InvalidOperationException or TimeoutException or OperationCanceledException)
        {
            if (!_exiting && ReferenceEquals(client, _client))
                _hud.ShowFeedback("暂未收到复活技能确认");
        }
    }
}
