namespace Astra.Network;

public sealed partial class BackendClient
{
    public async Task SubmitEventAsync(string name, IReadOnlyDictionary<string, string>? properties = null,
        CancellationToken stop = default) =>
        await AuthorizedAsync<object>(HttpMethod.Post, "v1/events", new { Name = name, Properties = properties }, stop);
}
