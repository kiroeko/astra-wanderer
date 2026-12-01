namespace Astra.Network;

public sealed record BackendPlayerPosition(int X, int Y, int Z);

public sealed record BackendPlayerSave(string ProtagonistId, string WorldId, string WorldMode,
    int WorldLevel, string StoryStage, BackendPlayerPosition Position);

public sealed partial class BackendClient
{
    public Task<BackendPlayerSave> PlayerSaveAsync(CancellationToken stop = default) =>
        AuthorizedAsync<BackendPlayerSave>(HttpMethod.Get, "v1/player-save", null, stop);

    public Task<BackendPlayerSave> CompleteArrivalAsync(CancellationToken stop = default) =>
        AuthorizedAsync<BackendPlayerSave>(HttpMethod.Put, "v1/player-save/intro", null, stop);
}
