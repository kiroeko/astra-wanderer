using Astra.Network;

// Included only in the isolated Godot test project.
namespace Astra.Game;

public partial class ArenaClient
{
    public int SkywayHeight() =>
        _client is { } client && client.TryAuthoritativeActor(client.ActorId, out var actor) ? actor.Position.Y : int.MinValue;

    public int SkywayGuardHealth(int index) =>
        _client is { } client && client.TryAuthoritativeActor((1U << 31) + (uint)index, out var actor) ? actor.Health : -1;

    public int SkywayVisiblePlayers()
    {
        var count = 0;
        if (_client is { } client)
            foreach (var actor in client.LatestActors)
                if (actor.Id < 1U << 31)
                    count++;
        return count;
    }

    public string SkywayEpoch() => _client?.Epoch.ToString() ?? "0";
    public string SkywayActor() => _client?.ActorId.ToString() ?? "0";
}
