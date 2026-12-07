use std::io;

use async_trait::async_trait;
use praisonai::error::{Error, Result};
use praisonai::tools::Tool;
use praisonai::Agent;
use reqwest::Client;
use serde::Deserialize;
use serde_json::{json, Value};

#[derive(Deserialize)]
struct Configuration {
    url: String,
    token: String,
    model: String,
    instructions: String,
    prompt: String,
    max_iterations: usize,
    tools: Vec<Definition>,
}

#[derive(Deserialize)]
struct Definition {
    name: String,
    description: String,
    parameters: Value,
}

struct BoardTool {
    definition: Definition,
    client: Client,
    url: String,
    token: String,
}

#[async_trait]
impl Tool for BoardTool {
    fn name(&self) -> &str {
        &self.definition.name
    }

    fn description(&self) -> &str {
        &self.definition.description
    }

    fn parameters_schema(&self) -> Value {
        self.definition.parameters.clone()
    }

    async fn execute(&self, arguments: Value) -> Result<Value> {
        let response: Value = self
            .client
            .post(format!("{}/mcp", self.url))
            .bearer_auth(&self.token)
            .json(&json!({
                "jsonrpc": "2.0",
                "id": 1,
                "method": "tools/call",
                "params": {"name": self.name(), "arguments": arguments}
            }))
            .send()
            .await?
            .error_for_status()?
            .json()
            .await?;
        response["result"]["structuredContent"]
            .as_object()
            .map(|result| Value::Object(result.clone()))
            .ok_or_else(|| Error::agent("DeckLab did not confirm the tool result"))
    }
}

#[tokio::main(flavor = "current_thread")]
async fn main() -> Result<()> {
    let config: Configuration = serde_json::from_reader(io::stdin().lock())?;
    let client = Client::builder().no_proxy().build()?;
    let tools = config.tools.into_iter().map(|definition| BoardTool {
        definition,
        client: client.clone(),
        url: config.url.clone(),
        token: config.token.clone(),
    });
    let agent = Agent::new()
        .name("DeckLab visual case")
        .instructions(config.instructions)
        .model(config.model)
        .base_url(config.url.clone())
        .api_key(config.token.clone())
        .max_tokens(1200)
        .max_iterations(config.max_iterations)
        .memory(false)
        .tools(tools)
        .build()?;
    agent.run(&config.prompt).await?;
    Ok(())
}
