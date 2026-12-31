namespace Brewlet.Tool.Tests;

public sealed class BrewletCliTests
{
    [Fact]
    public void Build_passes_platforms_launch_then_dependencies_before_the_application()
    {
        var arguments = BrewletCli.BuildArguments(
            "registry.example.com/apps/api:v1",
            "/work/oci",
            ["linux/amd64", "linux/arm64/v8"],
            "/work/launch.json",
            new StagedLayers("/work/application", "/work/dependencies"),
            "/work/result.json");

        Assert.Equal(
            [
                "build", "registry.example.com/apps/api:v1", "--store", "/work/oci",
                "--platform", "linux/amd64", "--platform", "linux/arm64/v8",
                "--launch", "/work/launch.json",
                "--layer", "/work/dependencies:/app", "--layer", "/work/application:/app",
                "--result", "/work/result.json",
            ],
            arguments);
    }

    [Fact]
    public void Build_without_packages_or_store_uses_one_layer_and_the_cli_default_layout()
    {
        var arguments = BrewletCli.BuildArguments(
            "api:v1", null, ["linux/amd64"], "launch.json", new StagedLayers("app", null), null);

        Assert.Equal(["build", "api:v1", "--platform", "linux/amd64", "--launch", "launch.json", "--layer", "app:/app"], arguments);
    }

    [Fact]
    public void Build_needs_an_explicit_platform()
    {
        var refused = Assert.Throws<ProducerException>(() => BrewletCli.BuildArguments(
            "api:v1", null, [], "launch.json", new StagedLayers("app", null), null));

        Assert.StartsWith("InvalidPlatform:", refused.Message, StringComparison.Ordinal);
    }

    [Fact]
    public void Push_names_the_source_only_with_a_store()
    {
        Assert.Equal(["push", "api:v1"], BrewletCli.PushArguments("api:v1", null, null));
        Assert.Equal(
            ["push", "api:v1", "--store", "/oci", "--source", "api:v1", "--push-result", "push.json"],
            BrewletCli.PushArguments("api:v1", "/oci", "push.json"));
        Assert.Equal(["push", "localhost:5000/api:v1", "--insecure"], BrewletCli.PushArguments("localhost:5000/api:v1", null, null, insecure: true));
    }

    [Fact]
    public void Default_layout_matches_the_cli()
    {
        Assert.Equal(
            Path.Combine(".brewlet", "images", "registry.example.com_apps_api_v1"),
            BrewletCli.DefaultLayout("registry.example.com/apps/api:v1"));
    }

    [Theory]
    [InlineData("linux/amd64")]
    [InlineData("linux/arm64/v8")]
    public void Accepts_os_arch_and_variant(string platform) => BrewletCli.ValidatePlatform(platform);

    [Theory]
    [InlineData("linux")]
    [InlineData("Linux/amd64")]
    [InlineData("linux/amd64/v8/extra")]
    [InlineData("linux//amd64")]
    public void Refuses_malformed_platforms(string platform)
    {
        var refused = Assert.Throws<ProducerException>(() => BrewletCli.ValidatePlatform(platform));

        Assert.StartsWith("InvalidPlatform:", refused.Message, StringComparison.Ordinal);
    }
}
