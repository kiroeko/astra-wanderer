using System.Globalization;
using System.Text.Json.Serialization;

namespace Astra.Network;

public sealed record FarmCrop(
    [property: JsonPropertyName("planter")] string Planter,
    [property: JsonPropertyName("ready_at")] DateTimeOffset ReadyAt);

public sealed class FarmRoomState : IDisposable
{
    private readonly StateGraphBinding<FarmGraphFarm> _binding;

    public FarmRoomState(GameClient client) => _binding = FarmGraph.Bind(client);

    public event Action<AuthorityUpdate> Updated
    {
        add => _binding.Updated += value;
        remove => _binding.Updated -= value;
    }

    public FarmCrop? GetPlot(string key)
    {
        if (_binding.FindRoot("farm")?.Plots.GetValueOrDefault(key) is not { } crop)
            return null;
        if (!DateTimeOffset.TryParse(crop.ReadyAt, CultureInfo.InvariantCulture, DateTimeStyles.RoundtripKind, out var readyAt))
            throw new InvalidDataException("Invalid farm crop state.");
        return new(crop.Planter, readyAt);
    }

    public void Dispose() => _binding.Dispose();
}

public sealed record FarmReceipt(string Id, string Operation, string Plot, ulong Revision, BackendItem? Reward = null);
public enum FarmPlotOperation : byte { Planted = 1, Harvested = 2 }

public readonly record struct FarmPlotChange(int Plot, FarmPlotOperation Operation)
{
    public static FarmPlotChange[] Read(WorldNotice notice)
    {
        if (notice.Kind != 1)
            return [];
        var data = notice.Payload.Span;
        if (data.Length is < 2 or > 12 || data.Length % 2 != 0)
            throw new InvalidDataException("Invalid farm plot changes.");
        var changes = new FarmPlotChange[data.Length / 2];
        var previous = 0;
        for (var i = 0; i < changes.Length; i++)
        {
            var plot = data[2 * i];
            var operation = (FarmPlotOperation)data[2 * i + 1];
            if (plot <= previous || plot > 6 || operation is not (FarmPlotOperation.Planted or FarmPlotOperation.Harvested))
                throw new InvalidDataException("Invalid farm plot or operation.");
            changes[i] = new(plot, operation);
            previous = plot;
        }
        return changes;
    }
}

public sealed partial class BackendClient
{
    public Task<FarmReceipt> TendFarmAsync(string room, string character, string plot, string operation,
        string requestId, CancellationToken stop = default) =>
        AuthorizedAsync<FarmReceipt>(HttpMethod.Post, $"v1/rooms/{Uri.EscapeDataString(room)}/farm/{Uri.EscapeDataString(plot)}",
            new { CharacterId = character, Operation = operation }, stop, requestId);
}
