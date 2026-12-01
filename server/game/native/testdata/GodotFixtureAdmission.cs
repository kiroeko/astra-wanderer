namespace Astra.Game;

// Fixture-only entry for scenarios that explicitly provision a test room.
public partial class BackendLobby
{
    public void JoinFixtureRoom(string room) => Run(async stop =>
    {
        if (SelectedCharacter() is { } character)
            EnterActivity(await _backend!.ReserveAsync(room, character.Id, stop));
    });
}
