using System.Text.Json;
using System.Text.Json.Serialization;

namespace Astra.Network;

public sealed record FarmCrop(
    [property: JsonPropertyName("planter")] string Planter,
    [property: JsonPropertyName("ready_at")] DateTimeOffset ReadyAt)
{
    public static FarmCrop FromRecord(ReadOnlySpan<byte> data) =>
        JsonSerializer.Deserialize<FarmCrop>(data) ?? throw new JsonException("Invalid farm crop.");
}

public sealed record FarmReceipt(string Id, string Operation, string Plot, ulong Revision, BackendItem? Reward = null);

public sealed partial class BackendClient
{
    public Task<FarmReceipt> TendFarmAsync(string room, string character, string plot, string operation,
        string requestId, CancellationToken stop = default) =>
        AuthorizedAsync<FarmReceipt>(HttpMethod.Post, $"v1/rooms/{Uri.EscapeDataString(room)}/farm/{Uri.EscapeDataString(plot)}",
            new { CharacterId = character, Operation = operation }, stop, requestId);
}
