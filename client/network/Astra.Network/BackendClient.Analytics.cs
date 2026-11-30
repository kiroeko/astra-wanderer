using System.Text.Json;

namespace Astra.Network;

public sealed record BackendAnalyticsEvent(string Id, string Kind, string Mode, string Room,
    DateTimeOffset OccurredAt, JsonElement Properties);

public sealed partial class BackendClient
{
    public Task SubmitAnalyticsAsync(IReadOnlyList<BackendAnalyticsEvent> events, CancellationToken stop = default) =>
        AuthorizedAsync<object>(HttpMethod.Post, "v1/analytics/events", new { Events = events }, stop);
}
