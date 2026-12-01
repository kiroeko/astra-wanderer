namespace Astra.Network;

public sealed record BackendActivity(string Key, string Name, int Players, bool Solo, bool Multiplayer);
public sealed record BackendActivityEntry(BackendGrant? Grant, BackendMatch? Match);

public sealed partial class BackendClient
{
    public Task<BackendActivity[]> ActivitiesAsync(CancellationToken stop = default) =>
        AuthorizedAsync<BackendActivity[]>(HttpMethod.Get, "v1/activities", null, stop);

    public Task<BackendActivityEntry> EnterActivityAsync(string activity, bool multiplayer, string? party = null,
        CancellationToken stop = default) =>
        AuthorizedAsync<BackendActivityEntry>(HttpMethod.Post, $"v1/activities/{Uri.EscapeDataString(activity)}/enter",
            new { Play = multiplayer ? "multiplayer" : "solo", PartyId = party ?? "" }, stop);
}
